// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package jobs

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

	"github.com/qubesight/control-plane/internal/secrets"
)

// HTTPJobStore implements Store by delegating to control-plane internal HTTP API.
// This allows background workers running in separate processes or containers to manage
// durable background jobs without direct PostgreSQL connections.
type HTTPJobStore struct {
	baseURL    string
	token      string
	httpClient *http.Client
}

// NewHTTPJobStore creates a new HTTPJobStore targeting the control-plane base URL.
func NewHTTPJobStore(baseURL, token string) *HTTPJobStore {
	cleanURL := strings.TrimRight(baseURL, "/")
	return &HTTPJobStore{
		baseURL: cleanURL,
		token:   token,
		httpClient: &http.Client{
			Timeout: 15 * time.Second,
		},
	}
}

func (s *HTTPJobStore) doRequest(ctx context.Context, method, path string, body interface{}, out interface{}) error {
	var bodyReader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("marshal request body: %w", err)
		}
		bodyReader = bytes.NewReader(data)
	}

	reqURL := s.baseURL + path
	req, err := http.NewRequestWithContext(ctx, method, reqURL, bodyReader)
	if err != nil {
		return fmt.Errorf("create http request: %w", err)
	}

	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if s.token != "" {
		req.Header.Set("X-Internal-Token", s.token)
		req.Header.Set("Authorization", "Bearer "+s.token)
	}

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("http job store call failed (%s %s): %s", method, path, secrets.RedactString(err.Error()))
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return ErrJobNotFound
	}
	if resp.StatusCode == http.StatusConflict {
		return ErrLeaseHeld
	}
	if resp.StatusCode == http.StatusGone {
		return ErrJobFinished
	}
	if resp.StatusCode == http.StatusBadRequest {
		respBytes, _ := io.ReadAll(resp.Body)
		str := string(respBytes)
		if strings.Contains(str, ErrInvalidTTL.Error()) || strings.Contains(str, "ttl_seconds must be positive") {
			return ErrInvalidTTL
		}
		return fmt.Errorf("http job store error 400: %s", secrets.RedactString(strings.TrimSpace(str)))
	}
	if resp.StatusCode >= 400 {
		respBytes, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("http job store error %d: %s", resp.StatusCode, secrets.RedactString(strings.TrimSpace(string(respBytes))))
	}

	if out != nil && resp.StatusCode != http.StatusNoContent {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
	}
	return nil
}

func (s *HTTPJobStore) CreateJob(ctx context.Context, job *Job) error {
	return s.doRequest(ctx, http.MethodPost, "/api/v1/internal/jobs", job, nil)
}

func (s *HTTPJobStore) GetJob(ctx context.Context, id string) (*Job, error) {
	var job Job
	path := fmt.Sprintf("/api/v1/internal/jobs?id=%s", url.QueryEscape(id))
	if err := s.doRequest(ctx, http.MethodGet, path, nil, &job); err != nil {
		return nil, err
	}
	return &job, nil
}

func (s *HTTPJobStore) AcquireLease(ctx context.Context, jobID, workerID string, ttl time.Duration) (*Job, error) {
	if ttl <= 0 || !time.Now().Add(ttl).After(time.Now()) {
		return nil, ErrInvalidTTL
	}
	secs := int(ttl.Seconds())
	if secs <= 0 {
		return nil, ErrInvalidTTL
	}
	req := LeaseRequest{
		JobID:      jobID,
		WorkerID:   workerID,
		TTLSeconds: secs,
	}
	var job Job
	if err := s.doRequest(ctx, http.MethodPost, "/api/v1/internal/jobs/lease/acquire", req, &job); err != nil {
		return nil, err
	}
	return &job, nil
}

func (s *HTTPJobStore) RenewLease(ctx context.Context, jobID, workerID string, ttl time.Duration) error {
	if ttl <= 0 || !time.Now().Add(ttl).After(time.Now()) {
		return ErrInvalidTTL
	}
	secs := int(ttl.Seconds())
	if secs <= 0 {
		return ErrInvalidTTL
	}
	req := LeaseRequest{
		JobID:      jobID,
		WorkerID:   workerID,
		TTLSeconds: secs,
	}
	return s.doRequest(ctx, http.MethodPost, "/api/v1/internal/jobs/lease/renew", req, nil)
}

func (s *HTTPJobStore) UpdateProgress(ctx context.Context, jobID, workerID, stage, item string, done, total int, events uint64, checkpoint string) error {
	req := ProgressRequest{
		JobID:      jobID,
		WorkerID:   workerID,
		Stage:      stage,
		Item:       item,
		Done:       done,
		Total:      total,
		Events:     events,
		Checkpoint: checkpoint,
	}
	return s.doRequest(ctx, http.MethodPost, "/api/v1/internal/jobs/progress", req, nil)
}

func (s *HTTPJobStore) CompleteJob(ctx context.Context, jobID, workerID string) error {
	req := CompleteRequest{
		JobID:    jobID,
		WorkerID: workerID,
	}
	return s.doRequest(ctx, http.MethodPost, "/api/v1/internal/jobs/complete", req, nil)
}

func (s *HTTPJobStore) FailJob(ctx context.Context, jobID, workerID, errStr string) error {
	req := FailRequest{
		JobID:    jobID,
		WorkerID: workerID,
		Error:    errStr,
	}
	return s.doRequest(ctx, http.MethodPost, "/api/v1/internal/jobs/fail", req, nil)
}

func (s *HTTPJobStore) CancelJob(ctx context.Context, jobID string) error {
	req := CancelRequest{
		JobID: jobID,
	}
	return s.doRequest(ctx, http.MethodPost, "/api/v1/internal/jobs/cancel", req, nil)
}

func (s *HTTPJobStore) FindResumableJobs(ctx context.Context, jobType string) ([]*Job, error) {
	path := "/api/v1/internal/jobs/resumable"
	if jobType != "" {
		path += "?type=" + url.QueryEscape(jobType)
	}
	var resp struct {
		Jobs []*Job `json:"jobs"`
	}
	if err := s.doRequest(ctx, http.MethodGet, path, nil, &resp); err != nil {
		return nil, err
	}
	return resp.Jobs, nil
}
