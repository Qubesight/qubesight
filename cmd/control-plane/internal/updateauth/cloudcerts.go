// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updateauth

// Embedded trust data for cloud identity proofs (2.0.101):
//   - aws_iid_rsa_certs.pem: regional RSA certificates that verify the "signature" endpoint of the AWS EC2 instance identity document (from the AWS documentation).
//     Lambda environment variables hold at most 4 KB; 34 region certificates do not fit there, so they are embedded in the binary. QS_AWS_IID_CERTS_PEM
//     is only for EXTRA certificates (a new region).
//   - azure_roots.pem / azure_intermediates.pem: the chain of the certificate that signs the Azure IMDS attested document (PKCS#7).

import (
	"bufio"
	"bytes"
	"crypto/x509"
	_ "embed"
	"encoding/pem"
	"strings"
)

//go:embed aws_iid_rsa_certs.pem
var awsIIDRSACertsPEM []byte

//go:embed azure_roots.pem
var azureRootsPEM []byte

//go:embed azure_intermediates.pem
var azureIntermediatesPEM []byte

// DefaultAWSRegionCerts are the embedded AWS regional RSA certificates (region -> certificate).
func DefaultAWSRegionCerts() map[string]*x509.Certificate {
	out := map[string]*x509.Certificate{}
	region := ""
	var block bytes.Buffer
	in := false
	sc := bufio.NewScanner(bytes.NewReader(awsIIDRSACertsPEM))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if r, ok := strings.CutPrefix(line, "# region:"); ok {
			region = strings.TrimSpace(r)
			continue
		}
		if strings.HasPrefix(line, "-----BEGIN CERTIFICATE-----") {
			in = true
			block.Reset()
		}
		if in {
			block.WriteString(line + "\n")
		}
		if strings.HasPrefix(line, "-----END CERTIFICATE-----") && in {
			in = false
			if b, _ := pem.Decode(block.Bytes()); b != nil && region != "" {
				if c, err := x509.ParseCertificate(b.Bytes); err == nil {
					out[region] = c
				}
			}
			region = ""
		}
	}
	return out
}

func pemCerts(data []byte) []*x509.Certificate {
	var out []*x509.Certificate
	for {
		var b *pem.Block
		b, data = pem.Decode(data)
		if b == nil {
			return out
		}
		if c, err := x509.ParseCertificate(b.Bytes); err == nil {
			out = append(out, c)
		}
	}
}

// DefaultAzureRoots / DefaultAzureIntermediates: the embedded Azure attested document chain.
func DefaultAzureRoots() *x509.CertPool {
	p := x509.NewCertPool()
	for _, c := range pemCerts(azureRootsPEM) {
		p.AddCert(c)
	}
	return p
}

func DefaultAzureIntermediates() []*x509.Certificate { return pemCerts(azureIntermediatesPEM) }
