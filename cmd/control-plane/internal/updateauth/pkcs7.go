// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updateauth

// A minimal PKCS#7/CMS SignedData verifier (RFC 5652): only as much as the Azure IMDS "attested document" needs. No external dependencies.
// Supported: a single signer, issuerAndSerialNumber identity, RSA PKCS#1 v1.5 + SHA-256/384/512 (and legacy SHA-1), signatures with or without
// signed attributes. Azure currently uses SHA-256/RSA without attributes (2026-11-17, verified against a real document).

import (
	"bytes"
	"crypto"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"errors"
	"fmt"
	"math/big"
)

var (
	oidSignedData    = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 7, 2}
	oidData          = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 7, 1}
	oidMessageDigest = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 9, 4}
	oidContentType   = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 9, 3}
	oidSHA1          = asn1.ObjectIdentifier{1, 3, 14, 3, 2, 26}
	oidSHA256        = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 2, 1}
	oidSHA384        = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 2, 2}
	oidSHA512        = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 2, 3}
)

type p7ContentInfo struct {
	ContentType asn1.ObjectIdentifier
	Content     asn1.RawValue `asn1:"explicit,optional,tag:0"`
}

type p7EncapContent struct {
	EContentType asn1.ObjectIdentifier
	EContent     asn1.RawValue `asn1:"explicit,optional,tag:0"`
}

type p7SignedData struct {
	Version          int
	DigestAlgorithms []pkix.AlgorithmIdentifier `asn1:"set"`
	EncapContent     p7EncapContent
	Certificates     asn1.RawValue  `asn1:"optional,tag:0"`
	CRLs             asn1.RawValue  `asn1:"optional,tag:1"`
	SignerInfos      []p7SignerInfo `asn1:"set"`
}

type p7IssuerSerial struct {
	Issuer asn1.RawValue
	Serial *big.Int
}

type p7Attribute struct {
	Type   asn1.ObjectIdentifier
	Values asn1.RawValue `asn1:"set"`
}

type p7SignerInfo struct {
	Version            int
	SID                p7IssuerSerial
	DigestAlgorithm    pkix.AlgorithmIdentifier
	SignedAttrs        asn1.RawValue `asn1:"optional,tag:0"`
	SignatureAlgorithm pkix.AlgorithmIdentifier
	Signature          []byte
	UnsignedAttrs      asn1.RawValue `asn1:"optional,tag:1"`
}

// p7Verified is the content of a PKCS#7 whose signature has been verified, and its signer certificate (the chain is verified separately).
type p7Verified struct {
	Content []byte
	Signer  *x509.Certificate
	Certs   []*x509.Certificate
}

func p7Hash(oid asn1.ObjectIdentifier) (crypto.Hash, error) {
	// Some signers (including Azure IMDS) write the OID of the signature algorithm into the digestAlgorithm field (sha256WithRSAEncryption etc.).
	switch {
	case oid.Equal(asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 1, 11}):
		return crypto.SHA256, nil
	case oid.Equal(asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 1, 12}):
		return crypto.SHA384, nil
	case oid.Equal(asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 1, 13}):
		return crypto.SHA512, nil
	case oid.Equal(asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 1, 5}):
		return crypto.SHA1, nil
	case oid.Equal(oidSHA256):
		return crypto.SHA256, nil
	case oid.Equal(oidSHA384):
		return crypto.SHA384, nil
	case oid.Equal(oidSHA512):
		return crypto.SHA512, nil
	case oid.Equal(oidSHA1):
		return crypto.SHA1, nil
	}
	return 0, fmt.Errorf("desteklenmeyen özet algoritması %v", oid)
}

// verifyPKCS7 parses a DER PKCS#7 SignedData and verifies the signer's signature. The certificate chain is NOT verified (the caller does that).
func verifyPKCS7(der []byte) (*p7Verified, error) {
	var ci p7ContentInfo
	rest, err := asn1.Unmarshal(der, &ci)
	if err != nil || len(bytes.TrimRight(rest, "\x00")) != 0 {
		return nil, errors.New("PKCS#7 okunamadı")
	}
	if !ci.ContentType.Equal(oidSignedData) {
		return nil, errors.New("PKCS#7 SignedData değil")
	}
	var sd p7SignedData
	if _, err := asn1.Unmarshal(ci.Content.Bytes, &sd); err != nil {
		return nil, fmt.Errorf("SignedData okunamadı: %w", err)
	}
	if !sd.EncapContent.EContentType.Equal(oidData) {
		return nil, errors.New("PKCS#7 içerik türü data değil")
	}
	var content []byte
	if _, err := asn1.Unmarshal(sd.EncapContent.EContent.Bytes, &content); err != nil || len(content) == 0 {
		return nil, errors.New("PKCS#7 içeriği yok (ayrık imza desteklenmez)")
	}
	certs, err := x509.ParseCertificates(sd.Certificates.Bytes)
	if err != nil || len(certs) == 0 {
		return nil, errors.New("PKCS#7 imzalayan sertifikası yok")
	}
	if len(sd.SignerInfos) != 1 {
		return nil, fmt.Errorf("PKCS#7: tam bir imzalayan beklenir (%d)", len(sd.SignerInfos))
	}
	si := sd.SignerInfos[0]
	var signer *x509.Certificate
	for _, c := range certs {
		if c.SerialNumber.Cmp(si.SID.Serial) == 0 && bytes.Equal(c.RawIssuer, si.SID.Issuer.FullBytes) {
			signer = c
			break
		}
	}
	if signer == nil {
		return nil, errors.New("PKCS#7 imzalayan sertifikası bulunamadı")
	}
	h, err := p7Hash(si.DigestAlgorithm.Algorithm)
	if err != nil {
		return nil, err
	}
	pub, ok := signer.PublicKey.(*rsa.PublicKey)
	if !ok {
		return nil, errors.New("PKCS#7 imzalayanı RSA değil")
	}
	signed := content
	if len(si.SignedAttrs.Bytes) > 0 {
		// Signed attributes: the signature is over the DER encoding of the attributes as a SET OF (tag 0x31); messageDigest must be the digest of the content.
		attrsDER := append([]byte{0x31}, si.SignedAttrs.FullBytes[1:]...)
		var attrs []p7Attribute
		if _, err := asn1.UnmarshalWithParams(attrsDER, &attrs, "set"); err != nil {
			return nil, fmt.Errorf("imzalı öznitelikler okunamadı: %w", err)
		}
		var md []byte
		var ctOK bool
		for _, a := range attrs {
			switch {
			case a.Type.Equal(oidMessageDigest):
				if _, err := asn1.Unmarshal(a.Values.Bytes, &md); err != nil {
					return nil, errors.New("messageDigest okunamadı")
				}
			case a.Type.Equal(oidContentType):
				var ct asn1.ObjectIdentifier
				if _, err := asn1.Unmarshal(a.Values.Bytes, &ct); err == nil && ct.Equal(oidData) {
					ctOK = true
				}
			}
		}
		hh := h.New()
		hh.Write(content)
		if md == nil || !bytes.Equal(md, hh.Sum(nil)) || !ctOK {
			return nil, errors.New("PKCS#7 içerik özeti imzalı öznitelikle uyuşmuyor")
		}
		signed = attrsDER
	}
	hh := h.New()
	hh.Write(signed)
	if err := rsa.VerifyPKCS1v15(pub, h, hh.Sum(nil), si.Signature); err != nil {
		return nil, errors.New("PKCS#7 imzası doğrulanamadı")
	}
	return &p7Verified{Content: content, Signer: signer, Certs: certs}, nil
}
