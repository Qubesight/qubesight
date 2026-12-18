// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package updateauth is the download authorization of the update channel (server side): only installations that prove an Enterprise license
// can download packages. The manifest (channels/<channel>/manifest.json + .sig) is public; the packages (patches/...) are in a private store and
// CloudFront serves them only with a SIGNED URL (CloudFront signed URL, custom policy). This package's Authorize function produces the signed URL:
//
//	POST https://updates.qubesight.io/v1/authorize   {"proof": {...}, "channel": "stable", "path": "patches/2.1.0/...", "installed": "2.0.9"}
//	-> 200 {"query": "Policy=...&Signature=...&Key-Pair-Id=...", "expires_at": "..."}
//
// Proof types:
//   - "license": the offline license file (JWS) loaded into the product, itself. It is verified with the product's embedded release signing key (the product's
//     own verifier: license.ValidateToken), its edition must be "enterprise", and it must not have expired (grace period included).
//   - "aws-iid": on an AWS Marketplace installation, the instance's AWS-signed identity document (instance identity document + signature). The signature is verified with AWS's
//     region certificate; the document's marketplaceProductCodes must contain our product code (the instance was launched from our Marketplace AMI).
//     The region certificates are embedded in the binary (cloudcerts.go; 2.0.101): the document is verified with the certificate of its own "region" field.
//   - "azure-attested": on an Azure Marketplace installation, the IMDS attested document (PKCS#7, signed by Microsoft; azure.go, 2.0.101).
//
// The same code runs in two forms: AWS Lambda (cmd/control-plane/updateauth, function URL behind CloudFront) and, for tests/E2E, a
// local fake server (the same Authorize + an imitation of CloudFront's signed URL check).
package updateauth

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/license"
)

// Proof is the license proof sent by the product.
type Proof struct {
	Type string `json:"type"` // license | aws-iid | azure-attested
	// License: the text of the offline license file (JWS).
	License string `json:"license,omitempty"`
	// Document / Signature: the AWS instance identity document (JSON text) and its signature (base64). azure-attested: Signature = PKCS#7 (base64), Document is empty.
	Document  string `json:"document,omitempty"`
	Signature string `json:"signature,omitempty"`
	// DeploymentID: in a "community" proof, the random identity the installation generated itself (community.go).
	DeploymentID string `json:"deployment_id,omitempty"`
}

// Request is the /v1/authorize body.
type Request struct {
	Proof     Proof  `json:"proof"`
	Channel   string `json:"channel"`
	Path      string `json:"path"`
	Installed string `json:"installed,omitempty"`
}

// Grant is a short-lived download authorization: the query to append to the package URL and its expiry time.
type Grant struct {
	Query     string    `json:"query"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Subject is whom the proof belongs to (only for logging/abuse tracking; not returned in the response).
type Subject struct {
	Kind       string // license | aws | azure | community
	LicenseID  string
	CustomerID string
	Account    string
	Instance   string
}

// Config holds the authorizer's settings.
type Config struct {
	// LicenseKeys: the keys that verify the license JWS (in production license.NewEmbeddedTrustedKeyStore(): the SAME root as the product).
	LicenseKeys *license.TrustedKeyStore
	// AWSRegionCerts: region -> AWS instance identity document signing certificate (in production DefaultAWSRegionCerts, embedded).
	AWSRegionCerts map[string]*x509.Certificate
	// AWSCerts: extra certificates (without a region mapping; they are tried if there is no certificate for the document's region). If both are empty, aws-iid is not accepted.
	AWSCerts []*x509.Certificate
	// AWSProductCodes: our Marketplace product codes (the document must contain one).
	AWSProductCodes []string
	// AzureRoots / AzureIntermediates / AzureFetch / AzurePlans: azure-attested verification (not accepted if AzurePlans is empty).
	AzureRoots         *x509.CertPool
	AzureIntermediates []*x509.Certificate
	AzureFetch         func(url string) (*x509.Certificate, error)
	AzurePlans         []AzurePlanRule
	// Community: the anonymous download path for unlicensed installations (community.go); starts disabled.
	Community CommunityConfig
	// TrustedProxyHops: how many steps back from the end of X-Forwarded-For the client IP is read (the Lambda configuration gives 1: the Lambda function URL appends the CloudFront
	// edge at the end, and CloudFront adds the viewer's address before it). A forged header can be prepended but not appended.
	TrustedProxyHops int
	// Resource: the URL pattern covered by the signed policy, e.g. "https://updates.qubesight.io/patches/*".
	Resource string
	// KeyPairID / SigningKey: the ID of the public key in the CloudFront trusted key group and its private half (RSA).
	KeyPairID  string
	SigningKey *rsa.PrivateKey
	TTL        time.Duration
	Now        func() time.Time
}

// Error is the error returned to the client (Status is the HTTP code; Code is machine-readable).
type Error struct {
	Status int
	Code   string
	Msg    string
	// RetryAfter: becomes the Retry-After header on a 429 response.
	RetryAfter time.Duration
}

func (e *Error) Error() string { return e.Msg }

func deny(code, format string, a ...any) *Error {
	return &Error{Status: 403, Code: code, Msg: fmt.Sprintf(format, a...)}
}

var (
	channelRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	pathRe    = regexp.MustCompile(`^patches/[A-Za-z0-9][A-Za-z0-9._+/-]{0,255}$`)
)

func (c *Config) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// Authorize verifies the proof and produces a short-lived download authorization.
func (c *Config) Authorize(req Request) (Grant, Subject, error) {
	return c.AuthorizeFrom(context.Background(), req, "")
}

// AuthorizeFrom is Authorize with the caller's context and (already resolved, see ClientIP) address; the address only matters for the
// anonymous Community proof, whose limits are per address.
func (c *Config) AuthorizeFrom(ctx context.Context, req Request, ip string) (Grant, Subject, error) {
	if !channelRe.MatchString(req.Channel) || !pathRe.MatchString(req.Path) || strings.Contains(req.Path, "..") {
		return Grant{}, Subject{}, &Error{Status: 400, Code: "bad_request", Msg: "channel/path geçersiz"}
	}
	var sub Subject
	var err error
	switch req.Proof.Type {
	case "license":
		sub, err = c.checkLicense(req.Proof.License)
	case "aws-iid":
		sub, err = c.checkAWS(req.Proof.Document, req.Proof.Signature)
	case "azure-attested":
		sub, err = c.checkAzure(req.Proof.Signature)
	case "community":
		sub, err = c.checkCommunity(ctx, req, ip)
	default:
		err = deny("proof_missing", "otomatik güncelleme Enterprise özelliğidir; lisans kanıtı (license, aws-iid ya da azure-attested) gönderilmedi")
	}
	if err != nil {
		return Grant{}, sub, err
	}
	if sub.Kind == "community" {
		res := ""
		if c.Community.ExactResource {
			res = c.exactResource(req.Path)
		}
		g, err := c.signFor(res, c.now().Add(c.Community.ttl()))
		return g, sub, err
	}
	g, err := c.Sign(c.now().Add(c.ttl()))
	return g, sub, err
}

// exactResource turns the Resource pattern ("https://host/patches/*") into the address of ONE package ("https://host/<path>").
func (c *Config) exactResource(path string) string {
	i := strings.Index(c.Resource, "/patches/")
	if i < 0 {
		return c.Resource
	}
	return c.Resource[:i+1] + path
}

func (c *Config) ttl() time.Duration {
	if c.TTL > 0 {
		return c.TTL
	}
	return 2 * time.Hour
}

func (c *Config) checkLicense(raw string) (Subject, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 64<<10 || c.LicenseKeys == nil {
		return Subject{}, deny("license_invalid", "lisans dosyası yok ya da okunamadı")
	}
	cl, err := license.ValidateToken(raw, c.LicenseKeys, c.now().UTC(), "", "", time.Time{})
	if err != nil {
		if errors.Is(err, license.ErrLicenseExpired) {
			return Subject{}, deny("license_expired", "lisansın süresi dolmuş")
		}
		return Subject{}, deny("license_invalid", "lisans doğrulanamadı")
	}
	sub := Subject{Kind: "license", LicenseID: cl.LicenseID, CustomerID: cl.CustomerID}
	if !strings.EqualFold(strings.TrimSpace(cl.Edition), "enterprise") {
		return sub, deny("not_enterprise", "otomatik güncelleme Enterprise özelliğidir (bu lisansın sürümü %q)", cl.Edition)
	}
	return sub, nil
}

// awsIdentity holds the used fields of the instance identity document.
type awsIdentity struct {
	AccountID               string   `json:"accountId"`
	InstanceID              string   `json:"instanceId"`
	Region                  string   `json:"region"`
	MarketplaceProductCodes []string `json:"marketplaceProductCodes"`
}

func (c *Config) checkAWS(doc, sigB64 string) (Subject, error) {
	if (len(c.AWSCerts) == 0 && len(c.AWSRegionCerts) == 0) || len(c.AWSProductCodes) == 0 {
		return Subject{}, deny("proof_unsupported", "bu kanal AWS kimlik kanıtını kabul etmiyor")
	}
	if doc == "" || len(doc) > 16<<10 {
		return Subject{}, deny("aws_invalid", "AWS kimlik belgesi yok")
	}
	sig, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(sigB64), ""))
	if err != nil || len(sig) == 0 {
		return Subject{}, deny("aws_invalid", "AWS kimlik imzası okunamadı")
	}
	// The document's region is read to choose the certificate (not yet trusted); the document (region
	// included) belongs to AWS only if the signature is verified with THAT region's certificate. If the region has no certificate, the extra certificates are tried.
	var id awsIdentity
	if err := json.Unmarshal([]byte(doc), &id); err != nil {
		return Subject{}, deny("aws_invalid", "AWS kimlik belgesi okunamadı")
	}
	cands := c.AWSCerts
	if rc, ok := c.AWSRegionCerts[strings.TrimSpace(id.Region)]; ok {
		cands = []*x509.Certificate{rc}
	}
	ok := false
	for _, cert := range cands {
		pub, isRSA := cert.PublicKey.(*rsa.PublicKey)
		if !isRSA {
			continue
		}
		s256 := sha256.Sum256([]byte(doc))
		s1 := sha1.Sum([]byte(doc))
		if rsa.VerifyPKCS1v15(pub, crypto.SHA256, s256[:], sig) == nil || rsa.VerifyPKCS1v15(pub, crypto.SHA1, s1[:], sig) == nil {
			ok = true
			break
		}
	}
	if !ok {
		return Subject{}, deny("aws_invalid", "AWS kimlik belgesinin imzası doğrulanamadı")
	}
	sub := Subject{Kind: "aws", Account: id.AccountID, Instance: id.InstanceID}
	for _, have := range id.MarketplaceProductCodes {
		for _, want := range c.AWSProductCodes {
			if have != "" && have == want {
				return sub, nil
			}
		}
	}
	return sub, deny("not_marketplace", "örnek QubeSight Marketplace AMI'sinden açılmamış (ürün kodu yok)")
}

// ---- CloudFront signed URL (custom policy) ----

// cfEncode is CloudFront's URL-safe base64 format: + -> -, = -> _, / -> ~.
func cfEncode(b []byte) string {
	return strings.NewReplacer("+", "-", "=", "_", "/", "~").Replace(base64.StdEncoding.EncodeToString(b))
}

func cfDecode(s string) ([]byte, error) {
	return base64.StdEncoding.DecodeString(strings.NewReplacer("-", "+", "_", "=", "~", "/").Replace(s))
}

type cfPolicy struct {
	Statement []struct {
		Resource  string `json:"Resource"`
		Condition struct {
			DateLessThan struct {
				EpochTime int64 `json:"AWS:EpochTime"`
			} `json:"DateLessThan"`
		} `json:"Condition"`
	} `json:"Statement"`
}

func policyJSON(resource string, exp time.Time) []byte {
	return []byte(`{"Statement":[{"Resource":` + strconv.Quote(resource) + `,"Condition":{"DateLessThan":{"AWS:EpochTime":` +
		strconv.FormatInt(exp.Unix(), 10) + `}}}]}`)
}

// Sign produces a CloudFront signed URL query valid for the whole Resource pattern until time exp (RSA-SHA1, CloudFront's
// signed URL format).
func (c *Config) Sign(exp time.Time) (Grant, error) { return c.signFor("", exp) }

// signFor signs for one resource (empty: the configured Resource pattern).
func (c *Config) signFor(resource string, exp time.Time) (Grant, error) {
	if resource == "" {
		resource = c.Resource
	}
	if c.SigningKey == nil || c.KeyPairID == "" || resource == "" {
		return Grant{}, &Error{Status: 500, Code: "not_configured", Msg: "imza anahtarı yapılandırılmamış"}
	}
	pol := policyJSON(resource, exp)
	h := sha1.Sum(pol)
	sig, err := rsa.SignPKCS1v15(rand.Reader, c.SigningKey, crypto.SHA1, h[:])
	if err != nil {
		return Grant{}, err
	}
	q := "Policy=" + cfEncode(pol) + "&Signature=" + cfEncode(sig) + "&Key-Pair-Id=" + url.QueryEscape(c.KeyPairID)
	return Grant{Query: q, ExpiresAt: exp.UTC().Truncate(time.Second)}, nil
}

// VerifySignedURL is an imitation of CloudFront's signed URL check (for the fake server and tests): the policy signature in the query must be valid,
// it must not have expired, and the requested URL must match the pattern in the policy.
func VerifySignedURL(fullURL string, query url.Values, pub *rsa.PublicKey, keyPairID string, now time.Time) error {
	if query.Get("Key-Pair-Id") != keyPairID {
		return errors.New("Key-Pair-Id bilinmiyor")
	}
	pol, err := cfDecode(query.Get("Policy"))
	if err != nil || len(pol) == 0 {
		return errors.New("Policy yok")
	}
	sig, err := cfDecode(query.Get("Signature"))
	if err != nil {
		return errors.New("Signature okunamadı")
	}
	h := sha1.Sum(pol)
	if rsa.VerifyPKCS1v15(pub, crypto.SHA1, h[:], sig) != nil {
		return errors.New("imza geçersiz")
	}
	var p cfPolicy
	if err := json.Unmarshal(pol, &p); err != nil || len(p.Statement) != 1 {
		return errors.New("politika okunamadı")
	}
	st := p.Statement[0]
	if now.Unix() >= st.Condition.DateLessThan.EpochTime {
		return errors.New("imzalı adresin süresi dolmuş")
	}
	res := st.Resource
	if strings.HasSuffix(res, "*") {
		if !strings.HasPrefix(fullURL, strings.TrimSuffix(res, "*")) {
			return errors.New("adres politikanın kapsamında değil")
		}
	} else if fullURL != res {
		return errors.New("adres politikanın kapsamında değil")
	}
	return nil
}

// ParseRSAPrivateKeyPEM reads a PKCS#1 or PKCS#8 RSA private key.
func ParseRSAPrivateKeyPEM(data []byte) (*rsa.PrivateKey, error) {
	b, _ := pem.Decode(data)
	if b == nil {
		return nil, errors.New("PEM özel anahtar okunamadı")
	}
	if k, err := x509.ParsePKCS1PrivateKey(b.Bytes); err == nil {
		return k, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(b.Bytes)
	if err != nil {
		return nil, err
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("anahtar RSA değil")
	}
	return rk, nil
}

// ParseCertsPEM, PEM sertifika listesini okur.
func ParseCertsPEM(data []byte) ([]*x509.Certificate, error) {
	var out []*x509.Certificate
	for {
		var b *pem.Block
		b, data = pem.Decode(data)
		if b == nil {
			break
		}
		if b.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(b.Bytes)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}
