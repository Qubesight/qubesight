// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updatechannel

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// IMDSBase is the EC2 instance metadata service (tests override it).
var IMDSBase = "http://169.254.169.254"

// AWSIdentity is the license proof of an AWS Marketplace installation: the instance identity document signed by AWS and its signature (read via IMDSv2).
// The document is not secret (account/instance ID, region, product codes); the channel server verifies the signature with AWS's regional certificate and
// looks for our Marketplace product code in the document. To be reachable from a container, the instance's metadata response hop limit must be at least 2
// (the CloudFormation templates set it up that way; the AWS License Manager check uses the same path).
func AWSIdentity(ctx context.Context) (doc, sig string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	hc := &http.Client{Transport: &http.Transport{Proxy: nil}} // the metadata service never goes through the proxy
	tr, err := http.NewRequestWithContext(ctx, http.MethodPut, IMDSBase+"/latest/api/token", nil)
	if err != nil {
		return "", "", err
	}
	tr.Header.Set("X-aws-ec2-metadata-token-ttl-seconds", "300")
	resp, err := hc.Do(tr)
	if err != nil {
		return "", "", fmt.Errorf("örnek meta veri hizmetine ulaşılamadı: %w", err)
	}
	tok, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(tok) == 0 {
		return "", "", fmt.Errorf("örnek meta veri belirteci alınamadı (HTTP %d)", resp.StatusCode)
	}
	get := func(path string) (string, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, IMDSBase+path, nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("X-aws-ec2-metadata-token", strings.TrimSpace(string(tok)))
		r, err := hc.Do(req)
		if err != nil {
			return "", err
		}
		defer r.Body.Close()
		b, err := io.ReadAll(io.LimitReader(r.Body, 16<<10))
		if err != nil || r.StatusCode != http.StatusOK {
			return "", fmt.Errorf("%s okunamadı (HTTP %d)", path, r.StatusCode)
		}
		return string(b), nil
	}
	if doc, err = get("/latest/dynamic/instance-identity/document"); err != nil {
		return "", "", err
	}
	if sig, err = get("/latest/dynamic/instance-identity/signature"); err != nil {
		return "", "", err
	}
	return doc, strings.TrimSpace(sig), nil
}

// AzureAttestedURL is the Azure IMDS attested document address (tests override it; a nonce is appended).
var AzureAttestedURL = "http://169.254.169.254/metadata/attested/document?api-version=2021-02-01"

// AzureAttested is the license proof of an Azure Marketplace installation (2.0.101): the attested document signed by Microsoft (PKCS#7, base64).
// nonce = the current Unix seconds (10 digits): the channel server uses it to tell the document is fresh (+/-15 min). The document is not secret (subscription and
// VM ID, plan); the channel server verifies the signature up to the Microsoft roots and looks for the QubeSight offer in the plan's publisher/product.
func AzureAttested(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	hc := &http.Client{Transport: &http.Transport{Proxy: nil}} // the metadata service never goes through the proxy
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, AzureAttestedURL+"&nonce="+strconv.FormatInt(time.Now().Unix(), 10), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Metadata", "true")
	resp, err := hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("Azure örnek meta veri hizmetine ulaşılamadı: %w", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil || resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("Azure attested document okunamadı (HTTP %d)", resp.StatusCode)
	}
	var out struct {
		Encoding  string `json:"encoding"`
		Signature string `json:"signature"`
	}
	if err := json.Unmarshal(b, &out); err != nil || !strings.EqualFold(out.Encoding, "pkcs7") || out.Signature == "" {
		return "", fmt.Errorf("Azure attested document beklenen biçimde değil")
	}
	return strings.TrimSpace(out.Signature), nil
}
