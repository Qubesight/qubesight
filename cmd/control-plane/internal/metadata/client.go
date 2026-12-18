// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package metadata

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// InternalClient is the interface that provides access to the control-plane's internal checkpoint and quarantine APIs.
// It is provided both by the HTTP-based HTTPInternalClient and by the Repository that goes directly to the database.
type InternalClient interface {
	SaveCheckpoint(ctx context.Context, cp *Checkpoint) error
	GetCheckpoint(ctx context.Context, sourceID, streamOrTopic, partitionOrShard string) (*Checkpoint, error)
	SaveQuarantine(ctx context.Context, q *QuarantinedEvent) error
	ListQuarantine(ctx context.Context, limit, offset int) ([]QuarantinedEvent, error)
}

// HTTPInternalClient lets a worker or external services reach the control-plane over REST.
type HTTPInternalClient struct {
	BaseURL    string
	Token      string
	HTTPClient *http.Client
}

// NewInternalClient creates a new HTTPInternalClient instance.
func NewInternalClient(baseURL, token string) *HTTPInternalClient {
	return &HTTPInternalClient{
		BaseURL: strings.TrimRight(baseURL, "/"),
		Token:   token,
		HTTPClient: &http.Client{
			Timeout: 10 * time.Second,
		},
	}
}

func (c *HTTPInternalClient) doRequest(req *http.Request) (*http.Response, error) {
	if c.Token != "" {
		req.Header.Set("X-Internal-Token", c.Token)
	}
	req.Header.Set("Content-Type", "application/json")
	return c.HTTPClient.Do(req)
}

func (c *HTTPInternalClient) SaveCheckpoint(ctx context.Context, cp *Checkpoint) error {
	body, err := json.Marshal(cp)
	if err != nil {
		return fmt.Errorf("serialize checkpoint: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/api/v1/internal/checkpoints", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	resp, err := c.doRequest(req)
	if err != nil {
		return fmt.Errorf("execute checkpoint save: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		respBody, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("checkpoint save failed with status %d: %s", resp.StatusCode, string(respBody))
	}
	return nil
}

func (c *HTTPInternalClient) GetCheckpoint(ctx context.Context, sourceID, streamOrTopic, partitionOrShard string) (*Checkpoint, error) {
	q := url.Values{}
	q.Set("source_id", sourceID)
	if streamOrTopic != "" {
		q.Set("stream", streamOrTopic)
	}
	if partitionOrShard != "" {
		q.Set("partition", partitionOrShard)
	}

	reqURL := fmt.Sprintf("%s/api/v1/internal/checkpoints?%s", c.BaseURL, q.Encode())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	resp, err := c.doRequest(req)
	if err != nil {
		return nil, fmt.Errorf("execute checkpoint get: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrNotFound
	}
	if resp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("checkpoint get failed with status %d: %s", resp.StatusCode, string(respBody))
	}

	var cp Checkpoint
	if err := json.NewDecoder(resp.Body).Decode(&cp); err != nil {
		return nil, fmt.Errorf("decode checkpoint: %w", err)
	}
	return &cp, nil
}

func (c *HTTPInternalClient) SaveQuarantine(ctx context.Context, q *QuarantinedEvent) error {
	payload := map[string]string{
		"source_type":  q.SourceType,
		"source_id":    q.SourceID,
		"raw_payload":  q.RawPayload,
		"error_detail": q.ErrorDetail,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("serialize quarantine: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/api/v1/internal/quarantine", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	resp, err := c.doRequest(req)
	if err != nil {
		return fmt.Errorf("execute quarantine save: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		respBody, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("quarantine save failed with status %d: %s", resp.StatusCode, string(respBody))
	}
	return nil
}

func (c *HTTPInternalClient) ListQuarantine(ctx context.Context, limit, offset int) ([]QuarantinedEvent, error) {
	reqURL := fmt.Sprintf("%s/api/v1/internal/quarantine?limit=%d&offset=%d", c.BaseURL, limit, offset)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	resp, err := c.doRequest(req)
	if err != nil {
		return nil, fmt.Errorf("execute quarantine list: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("quarantine list failed with status %d: %s", resp.StatusCode, string(respBody))
	}

	var result struct {
		Total int                `json:"total"`
		Items []QuarantinedEvent `json:"items"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("decode quarantine list: %w", err)
	}
	return result.Items, nil
}
