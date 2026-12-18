// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package jobs

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/secrets"
)

// InternalJobHandler serves internal API endpoints for durable background jobs,
// backed by a jobs.Store (typically PostgresJobStore).
type InternalJobHandler struct {
	store Store
	token string
}

func NewInternalJobHandler(store Store) *InternalJobHandler {
	return &InternalJobHandler{store: store}
}

func NewInternalJobHandlerWithToken(store Store, token string) *InternalJobHandler {
	return &InternalJobHandler{store: store, token: token}
}

// HandleJobs handles GET and POST on /api/v1/internal/jobs
func (h *InternalJobHandler) HandleJobs(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		id := r.URL.Query().Get("id")
		if id == "" {
			http.Error(w, `{"error":"id query parameter required"}`, http.StatusBadRequest)
			return
		}
		job, err := h.store.GetJob(r.Context(), id)
		if err != nil {
			h.writeError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(job)

	case http.MethodPost:
		var job Job
		if err := json.NewDecoder(r.Body).Decode(&job); err != nil {
			http.Error(w, `{"error":"invalid json body"}`, http.StatusBadRequest)
			return
		}
		if job.ID == "" || job.Type == "" {
			http.Error(w, `{"error":"job id and type required"}`, http.StatusBadRequest)
			return
		}
		if err := h.store.CreateJob(r.Context(), &job); err != nil {
			h.writeError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "created", "id": job.ID})

	default:
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
	}
}

// HandleResumable handles GET /api/v1/internal/jobs/resumable
func (h *InternalJobHandler) HandleResumable(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}
	jobType := r.URL.Query().Get("type")
	resumable, err := h.store.FindResumableJobs(r.Context(), jobType)
	if err != nil {
		h.writeError(w, err)
		return
	}
	if resumable == nil {
		resumable = []*Job{}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{"jobs": resumable})
}

// maxLeaseTTLSeconds defines the maximum duration in seconds that fits in time.Duration (int64 nanoseconds).
// Any value larger than this will overflow int64 when multiplied by time.Second.
const maxLeaseTTLSeconds = int64(math.MaxInt64 / time.Second)

// LeaseRequest payload for acquire and renew
type LeaseRequest struct {
	JobID      string `json:"job_id"`
	WorkerID   string `json:"worker_id"`
	TTLSeconds int    `json:"ttl_seconds"`
}

// HandleLeaseAcquire handles POST /api/v1/internal/jobs/lease/acquire
func (h *InternalJobHandler) HandleLeaseAcquire(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}
	var req LeaseRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.JobID == "" || req.WorkerID == "" {
		http.Error(w, `{"error":"job_id and worker_id required"}`, http.StatusBadRequest)
		return
	}
	if req.TTLSeconds <= 0 || int64(req.TTLSeconds) > maxLeaseTTLSeconds {
		h.writeError(w, ErrInvalidTTL)
		return
	}
	ttl := time.Duration(req.TTLSeconds) * time.Second
	if ttl <= 0 || !time.Now().Add(ttl).After(time.Now()) {
		h.writeError(w, ErrInvalidTTL)
		return
	}
	job, err := h.store.AcquireLease(r.Context(), req.JobID, req.WorkerID, ttl)
	if err != nil {
		h.writeError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(job)
}

// HandleLeaseRenew handles POST /api/v1/internal/jobs/lease/renew
func (h *InternalJobHandler) HandleLeaseRenew(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}
	var req LeaseRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.JobID == "" || req.WorkerID == "" {
		http.Error(w, `{"error":"job_id and worker_id required"}`, http.StatusBadRequest)
		return
	}
	if req.TTLSeconds <= 0 || int64(req.TTLSeconds) > maxLeaseTTLSeconds {
		h.writeError(w, ErrInvalidTTL)
		return
	}
	ttl := time.Duration(req.TTLSeconds) * time.Second
	if ttl <= 0 || !time.Now().Add(ttl).After(time.Now()) {
		h.writeError(w, ErrInvalidTTL)
		return
	}
	if err := h.store.RenewLease(r.Context(), req.JobID, req.WorkerID, ttl); err != nil {
		h.writeError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "renewed"})
}

// ProgressRequest payload for UpdateProgress
type ProgressRequest struct {
	JobID      string `json:"job_id"`
	WorkerID   string `json:"worker_id"`
	Stage      string `json:"stage"`
	Item       string `json:"item"`
	Done       int    `json:"done"`
	Total      int    `json:"total"`
	Events     uint64 `json:"events"`
	Checkpoint string `json:"checkpoint"`
}

// HandleProgress handles POST /api/v1/internal/jobs/progress
func (h *InternalJobHandler) HandleProgress(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}
	var req ProgressRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.JobID == "" || req.WorkerID == "" {
		http.Error(w, `{"error":"job_id and worker_id required"}`, http.StatusBadRequest)
		return
	}
	if err := h.store.UpdateProgress(r.Context(), req.JobID, req.WorkerID, req.Stage, req.Item, req.Done, req.Total, req.Events, req.Checkpoint); err != nil {
		h.writeError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
}

// CompleteRequest payload
type CompleteRequest struct {
	JobID    string `json:"job_id"`
	WorkerID string `json:"worker_id"`
}

// HandleComplete handles POST /api/v1/internal/jobs/complete
func (h *InternalJobHandler) HandleComplete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}
	var req CompleteRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.JobID == "" || req.WorkerID == "" {
		http.Error(w, `{"error":"job_id and worker_id required"}`, http.StatusBadRequest)
		return
	}
	if err := h.store.CompleteJob(r.Context(), req.JobID, req.WorkerID); err != nil {
		h.writeError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "completed"})
}

// FailRequest payload
type FailRequest struct {
	JobID    string `json:"job_id"`
	WorkerID string `json:"worker_id"`
	Error    string `json:"error"`
}

// HandleFail handles POST /api/v1/internal/jobs/fail
func (h *InternalJobHandler) HandleFail(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}
	var req FailRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.JobID == "" || req.WorkerID == "" {
		http.Error(w, `{"error":"job_id and worker_id required"}`, http.StatusBadRequest)
		return
	}
	if err := h.store.FailJob(r.Context(), req.JobID, req.WorkerID, req.Error); err != nil {
		h.writeError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "failed"})
}

// CancelRequest payload
type CancelRequest struct {
	JobID string `json:"job_id"`
}

// HandleCancel handles POST /api/v1/internal/jobs/cancel
func (h *InternalJobHandler) HandleCancel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}
	var req CancelRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.JobID == "" {
		http.Error(w, `{"error":"job_id required"}`, http.StatusBadRequest)
		return
	}
	if err := h.store.CancelJob(r.Context(), req.JobID); err != nil {
		h.writeError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "cancelled"})
}

func (h *InternalJobHandler) writeError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	if errors.Is(err, ErrJobNotFound) {
		status = http.StatusNotFound
	} else if errors.Is(err, ErrLeaseHeld) {
		status = http.StatusConflict
	} else if errors.Is(err, ErrJobFinished) {
		status = http.StatusGone
	} else if errors.Is(err, ErrInvalidTTL) {
		status = http.StatusBadRequest
	} else if strings.Contains(err.Error(), "owner mismatch") {
		status = http.StatusConflict
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"error":       secrets.RedactString(err.Error()),
		"status_code": strconv.Itoa(status),
	})
}

// Wrap wraps an http.HandlerFunc with AuthMiddleware using this handler's configured token.
func (h *InternalJobHandler) Wrap(next http.HandlerFunc) http.HandlerFunc {
	return AuthMiddleware(h.token, next)
}

// AuthMiddleware authenticates internal service calls using constant-time token comparison.
// It inspects X-Internal-Token header, then Authorization: Bearer <token>.
func AuthMiddleware(token string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		expectedSecret := token
		if expectedSecret == "" {
			expectedSecret = os.Getenv("INTERNAL_API_TOKEN")
			if expectedSecret == "" {
				expectedSecret = os.Getenv("WORKER_SHARED_SECRET")
			}
		}
		if expectedSecret == "" {
			http.Error(w, `{"error":"internal authentication is not configured"}`, http.StatusServiceUnavailable)
			return
		}
		reqToken := r.Header.Get("X-Internal-Token")
		if reqToken == "" {
			authHeader := r.Header.Get("Authorization")
			if strings.HasPrefix(authHeader, "Bearer ") {
				reqToken = strings.TrimPrefix(authHeader, "Bearer ")
			}
		}
		if subtle.ConstantTimeCompare([]byte(reqToken), []byte(expectedSecret)) != 1 {
			http.Error(w, `{"error":"unauthorized: invalid or missing internal token"}`, http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}
