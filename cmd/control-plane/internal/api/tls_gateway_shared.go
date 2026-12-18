// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/qubesight/control-plane/internal/tlsmgr"
	"net/http"
	"os"
	"strings"
)

// guiGateway holds the certificate endpoints of this node's front door (*tlsAdmin; a fake client in tests).
type guiGateway interface {
	gwStatus(ctx context.Context) (gwTLSState, error)
	gwExport(ctx context.Context) (gwExportResp, error)
	// gwInstall activates the cluster certificate with the "cluster" source; it returns the front door's response (status + body).
	gwInstall(ctx context.Context, certPEM, keyPEM string) (int, []byte, error)
	// gwCertificate is the chain the front door serves (PEM, not secret).
	gwCertificate(ctx context.Context) (string, error)
	// gwDNSLeaf adds only the DNS-named companion (tlsmgr/dnsleaf.go) to the active certificate.
	gwDNSLeaf(ctx context.Context, chainPEM string) (int, []byte, error)
}

type gwTLSState struct {
	Enabled bool           `json:"enabled"`
	Status  *tlsmgr.Status `json:"status"`
}

type gwExportResp struct {
	Certificate string      `json:"certificate"`
	PrivateKey  string      `json:"private_key"`
	Info        tlsmgr.Info `json:"info"`
}

var errGatewayAnswer = errors.New("ön kapı beklenmeyen bir yanıt verdi")

func (t *tlsAdmin) gwStatus(ctx context.Context) (gwTLSState, error) {
	var st gwTLSState
	status, data, err := t.do(ctx, http.MethodGet, "/tls", nil)
	if err != nil {
		return st, err
	}
	if status != http.StatusOK || json.Unmarshal(data, &st) != nil {
		return st, fmt.Errorf("%w (GET /tls %d)", errGatewayAnswer, status)
	}
	return st, nil
}

func (t *tlsAdmin) gwExport(ctx context.Context) (gwExportResp, error) {
	var ex gwExportResp
	status, data, err := t.do(ctx, http.MethodGet, "/tls/export", nil)
	if err != nil {
		return ex, err
	}
	if status != http.StatusOK || json.Unmarshal(data, &ex) != nil || ex.Certificate == "" || ex.PrivateKey == "" {
		return gwExportResp{}, fmt.Errorf("%w (GET /tls/export %d)", errGatewayAnswer, status)
	}
	return ex, nil
}

func (t *tlsAdmin) gwInstall(ctx context.Context, certPEM, keyPEM string) (int, []byte, error) {
	payload, _ := json.Marshal(map[string]string{"certificate": certPEM, "private_key": keyPEM})
	return t.do(ctx, http.MethodPost, "/tls/install", payload)
}

func (t *tlsAdmin) gwCertificate(ctx context.Context) (string, error) {
	status, data, err := t.do(ctx, http.MethodGet, "/tls/certificate", nil)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK || len(data) == 0 {
		return "", fmt.Errorf("%w (GET /tls/certificate %d)", errGatewayAnswer, status)
	}
	return string(data), nil
}

func (t *tlsAdmin) gwDNSLeaf(ctx context.Context, chainPEM string) (int, []byte, error) {
	payload, _ := json.Marshal(map[string]string{"certificate": chainPEM})
	return t.do(ctx, http.MethodPost, "/tls/dns-leaf", payload)
}

// nodeNameFromEnv is the cluster node name of this control-plane (QUBESIGHT_NODE_NAME; may be empty on the first node).
func nodeNameFromEnv() string { return strings.TrimSpace(os.Getenv("QUBESIGHT_NODE_NAME")) }
