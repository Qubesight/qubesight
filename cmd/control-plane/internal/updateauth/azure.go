// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updateauth

// "azure-attested" proof (2.0.101): on an Azure Marketplace installation, the virtual machine's IMDS "attested document"
// (GET http://169.254.169.254/metadata/attested/document?api-version=2021-02-01&nonce=<unix seconds>). The document is a PKCS#7 signed with
// Microsoft's metadata.azure.com certificate; its content: nonce, plan {publisher, product, name}, subscriptionId, vmId,
// timeStamp {createdOn, expiresOn}. Verification:
//   - the PKCS#7 signature is valid under the signer certificate (pkcs7.go);
//   - the signer certificate is for the name metadata.azure.com and chains to the embedded Microsoft/DigiCert roots (the intermediate is embedded or comes from AIA,
//     only from microsoft.com / digicert.com addresses; a downloaded intermediate MUST also chain to the same roots);
//   - nonce = the client's Unix seconds at request time: within +/-AzureMaxSkew of now (so the replay window stays short);
//   - the document has not expired (expiresOn);
//   - the plan publisher/product is in the allow list (an instance launched from our QubeSight Marketplace offer).

import (
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// AzurePlanRule: an allowed marketplace plan (publisher equal, product prefix matches; case-insensitive).
type AzurePlanRule struct {
	Publisher     string
	ProductPrefix string
}

// ParseAzurePlanRules: format "fklabs/qubesight,diger/urun".
func ParseAzurePlanRules(s string) []AzurePlanRule {
	var out []AzurePlanRule
	for _, part := range strings.Split(s, ",") {
		pub, prod, ok := strings.Cut(strings.TrimSpace(part), "/")
		if ok && strings.TrimSpace(pub) != "" && strings.TrimSpace(prod) != "" {
			out = append(out, AzurePlanRule{Publisher: strings.TrimSpace(pub), ProductPrefix: strings.TrimSpace(prod)})
		}
	}
	return out
}

// AzureMaxSkew: the maximum distance of the nonce time from now.
const AzureMaxSkew = 15 * time.Minute

type azureAttested struct {
	Nonce string `json:"nonce"`
	Plan  struct {
		Name      string `json:"name"`
		Product   string `json:"product"`
		Publisher string `json:"publisher"`
	} `json:"plan"`
	SubscriptionID string `json:"subscriptionId"`
	VMID           string `json:"vmId"`
	TimeStamp      struct {
		CreatedOn string `json:"createdOn"`
		ExpiresOn string `json:"expiresOn"`
	} `json:"timeStamp"`
}

// Azure's time format: "11/17/26 17:49:30 -0000".
func parseAzureTime(s string) (time.Time, error) {
	return time.Parse("01/02/06 15:04:05 -0700", strings.TrimSpace(s))
}

// aiaCache: intermediate certificates downloaded from AIA (once per cold start).
var aiaCache sync.Map

var aiaHosts = map[string]bool{"www.microsoft.com": true, "caissuers.microsoft.com": true, "cacerts.digicert.com": true}

// DefaultAIAFetch: downloads an intermediate certificate only from allowed Microsoft/DigiCert certificate addresses, with a 5 s timeout and a 16 KB limit.
func DefaultAIAFetch(raw string) (*x509.Certificate, error) {
	if v, ok := aiaCache.Load(raw); ok {
		return v.(*x509.Certificate), nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !aiaHosts[strings.ToLower(u.Hostname())] {
		return nil, fmt.Errorf("izin verilmeyen AIA adresi")
	}
	hc := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := hc.Get(u.String())
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
	if err != nil || resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("AIA indirilemedi (HTTP %d)", resp.StatusCode)
	}
	c, err := x509.ParseCertificate(b)
	if err != nil {
		if cs := pemCerts(b); len(cs) == 1 {
			c = cs[0]
		} else {
			return nil, fmt.Errorf("AIA sertifikası okunamadı")
		}
	}
	aiaCache.Store(raw, c)
	return c, nil
}

func (c *Config) checkAzure(sigB64 string) (Subject, error) {
	if c.AzureRoots == nil || len(c.AzurePlans) == 0 {
		return Subject{}, deny("proof_unsupported", "bu kanal Azure kimlik kanıtını kabul etmiyor")
	}
	der, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(sigB64), ""))
	if err != nil || len(der) == 0 || len(der) > 32<<10 {
		return Subject{}, deny("azure_invalid", "Azure kimlik belgesi okunamadı")
	}
	p7, err := verifyPKCS7(der)
	if err != nil {
		return Subject{}, deny("azure_invalid", "Azure kimlik belgesinin imzası doğrulanamadı")
	}
	now := c.now()
	inter := x509.NewCertPool()
	for _, ic := range c.AzureIntermediates {
		inter.AddCert(ic)
	}
	for _, pc := range p7.Certs {
		if pc != p7.Signer {
			inter.AddCert(pc)
		}
	}
	opts := x509.VerifyOptions{DNSName: "metadata.azure.com", Roots: c.AzureRoots, Intermediates: inter, CurrentTime: now,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}}
	if _, verr := p7.Signer.Verify(opts); verr != nil {
		// Unknown intermediate certificate: fetch it from AIA (allowed addresses only); it must still chain to the same roots.
		ok := false
		if c.AzureFetch != nil {
			for _, u := range p7.Signer.IssuingCertificateURL {
				if ic, ferr := c.AzureFetch(u); ferr == nil {
					inter.AddCert(ic)
					if _, err := p7.Signer.Verify(opts); err == nil {
						ok = true
						break
					}
				}
			}
		}
		if !ok {
			return Subject{}, deny("azure_invalid", "Azure kimlik belgesinin sertifikası güvenilir değil")
		}
	}
	var doc azureAttested
	if err := json.Unmarshal(p7.Content, &doc); err != nil {
		return Subject{}, deny("azure_invalid", "Azure kimlik belgesi okunamadı")
	}
	sub := Subject{Kind: "azure", Account: doc.SubscriptionID, Instance: doc.VMID}
	n, err := strconv.ParseInt(strings.TrimSpace(doc.Nonce), 10, 64)
	if err != nil {
		return sub, deny("azure_stale", "Azure kimlik belgesinin nonce değeri geçersiz")
	}
	if d := now.Sub(time.Unix(n, 0)); d > AzureMaxSkew || d < -AzureMaxSkew {
		return sub, deny("azure_stale", "Azure kimlik belgesi eski ya da saati kaymış (nonce)")
	}
	if exp, err := parseAzureTime(doc.TimeStamp.ExpiresOn); err != nil || !now.Before(exp) {
		return sub, deny("azure_stale", "Azure kimlik belgesinin süresi dolmuş")
	}
	for _, r := range c.AzurePlans {
		if strings.EqualFold(strings.TrimSpace(doc.Plan.Publisher), r.Publisher) &&
			strings.HasPrefix(strings.ToLower(strings.TrimSpace(doc.Plan.Product)), strings.ToLower(r.ProductPrefix)) {
			return sub, nil
		}
	}
	return sub, deny("not_marketplace", "sanal makine QubeSight Azure Marketplace teklifinden açılmamış (plan yok)")
}
