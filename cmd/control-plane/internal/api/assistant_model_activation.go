// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

// Activation of an incoming/ file runs in the background (2.0.141). Verifying a model of many gigabytes (GGUF header + SHA-256 over the whole file) takes
// minutes; the browser gives a request 15 s (ui/src/lib/api.ts) and the UI's proxy 10 min (ui/next.config.mjs proxyTimeout), so the work cannot hang on one open
// request: the POST validates and answers 202, the work runs on its own context, and the status shows its progress (`model_activation`), the same
// started-then-polled shape as the fitness check (assistant_model_check.go) and the browser upload's verification (assistant_model_upload.go).
//
// Crash safety: while the file is hashed nothing on the volume changes (the incoming file and the active model stay as they were). The first change is the
// atomic rename onto model.gguf inside activateFile, followed by the manifest and the generation. A restart of the control plane mid-way therefore leaves the
// old model active and the incoming file in place; only this in-memory state is lost.

// modelActivationKeep: how long a finished activation stays visible in the status (a page that is opened afterwards still sees the outcome).
const modelActivationKeep = 10 * time.Minute

// ModelActivation is the state of the activation of an incoming/ file (status field `model_activation`).
type ModelActivation struct {
	State       string     `json:"state"`           // running | done | failed
	File        string     `json:"file"`            // the incoming/ file
	Phase       string     `json:"phase,omitempty"` // running: hashing (header + SHA-256) | installing (replacing the active model)
	StartedBy   string     `json:"started_by,omitempty"`
	StartedAt   time.Time  `json:"started_at"`
	FinishedAt  *time.Time `json:"finished_at,omitempty"`
	HashedBytes int64      `json:"hashed_bytes"`
	TotalBytes  int64      `json:"total_bytes"`
	Model       string     `json:"model,omitempty"` // done: the name of the new active model
	Code        string     `json:"code,omitempty"`  // failed: refused | not_gguf | sha_mismatch | internal ...
	Error       string     `json:"error,omitempty"`
	ErrorEN     string     `json:"error_en,omitempty"`
}

type modelActivationState struct {
	mu     sync.Mutex
	cur    *ModelActivation
	hashed atomic.Int64
	clock  func() time.Time // tests
	hold   func()           // tests: called in the background run before the file is read
}

func (a *modelActivationState) now() time.Time {
	if a.clock != nil {
		return a.clock()
	}
	return time.Now()
}

// view is what the status shows: the running activation (with live progress) or the last finished one for modelActivationKeep.
func (a *modelActivationState) view() *ModelActivation {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cur == nil {
		return nil
	}
	out := *a.cur
	if out.State == "running" {
		out.HashedBytes = a.hashed.Load()
	} else if out.FinishedAt != nil && a.now().Sub(*out.FinishedAt) > modelActivationKeep {
		a.cur = nil
		return nil
	}
	return &out
}

func (a *modelActivationState) runningFile() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cur != nil && a.cur.State == "running" {
		return a.cur.File
	}
	return ""
}

func (a *modelActivationState) setPhase(phase string) {
	a.mu.Lock()
	if a.cur != nil && a.cur.State == "running" {
		a.cur.Phase = phase
	}
	a.mu.Unlock()
}

// startIncomingActivation validates the request and starts the activation in the background; it returns at once with the running state. Only one
// activation runs per node (409 activation_running). onDone is called once, by the goroutine that did the work.
func (s *AssistantService) startIncomingActivation(name, actor string, onDone func(*ModelManifest, error)) (ModelActivation, error) {
	if !s.localDir() {
		return ModelActivation{}, noVolumeErr(s)
	}
	if err := checkIncomingName(name); err != nil {
		return ModelActivation{}, err
	}
	a := &s.act
	a.mu.Lock()
	if a.cur != nil && a.cur.State == "running" {
		f := a.cur.File
		a.mu.Unlock()
		return ModelActivation{}, upErr(http.StatusConflict, "activation_running",
			Lf("başka bir model etkinleştirmesi sürüyor (%s); bitmesini bekleyin", "another model activation is running (%s); wait for it to finish", f), "file", f)
	}
	list, err := s.listIncoming()
	if err != nil {
		a.mu.Unlock()
		return ModelActivation{}, err
	}
	var f *IncomingFile
	for i := range list {
		if list[i].Name == name {
			f = &list[i]
		}
	}
	if f == nil {
		a.mu.Unlock()
		return ModelActivation{}, errL("dosya incoming/ klasöründe yok", "the file is not in the incoming/ folder")
	}
	if time.Since(f.ModifiedAt) < incomingSettle {
		a.mu.Unlock()
		return ModelActivation{}, errL("dosya hâlâ yazılıyor olabilir; birkaç saniye sonra yeniden deneyin", "the file may still be being written; try again in a few seconds")
	}
	// The file IS the active model (a hard link of model.gguf): recognised at once, nothing is hashed or changed.
	if s.isActiveFile(s.incomingFilePath(f.Name)) {
		a.mu.Unlock()
		return ModelActivation{}, errAlreadyActive()
	}
	a.hashed.Store(0)
	a.cur = &ModelActivation{State: "running", File: f.Name, Phase: "hashing", StartedBy: actor, StartedAt: a.now().UTC(), TotalBytes: f.Size}
	view := *a.cur
	a.mu.Unlock()

	go s.runIncomingActivation(*f, actor, onDone)
	return view, nil
}

func (s *AssistantService) runIncomingActivation(f IncomingFile, actor string, onDone func(*ModelManifest, error)) {
	a := &s.act
	var man ModelManifest
	var err error
	func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[assistant] model activation panic: %v", r)
				err = errL("etkinleştirme beklenmedik biçimde durdu", "the activation stopped unexpectedly")
			}
		}()
		// Not the request's context: the work must outlive a browser that gives up.
		ctx, cancel := context.WithTimeout(context.Background(), modelUploadVerifyBudget)
		defer cancel()
		if a.hold != nil {
			a.hold()
		}
		man, err = s.activateFile(ctx, s.incomingFilePath(f.Name), activateOpts{FileName: f.Name, Source: modelSourceServer, Actor: actor,
			Progress: func(n int64) { a.hashed.Store(n) }, Phase: a.setPhase})
	}()
	if errors.Is(err, os.ErrNotExist) {
		err = errL("dosya etkinleştirme sırasında incoming/ klasöründen kayboldu", "the file disappeared from the incoming/ folder during the activation")
	}
	fin := a.now().UTC()
	a.mu.Lock()
	if a.cur != nil {
		a.cur.FinishedAt, a.cur.Phase = &fin, ""
		if err != nil {
			a.cur.State = "failed"
			l := locOfErr(err)
			a.cur.Error, a.cur.ErrorEN, a.cur.Code = l.TR, l.EN, "refused"
			var ue *modelUploadErr
			if errors.As(err, &ue) {
				a.cur.Code = ue.code
			} else if lt := locText(nil); !errors.As(err, &lt) {
				a.cur.Code = "internal"
			}
			log.Printf("[assistant] model activation of %s failed: %s", f.Name, l.EN)
		} else {
			a.cur.State, a.cur.Model, a.cur.HashedBytes = "done", man.Name, a.cur.TotalBytes
		}
	}
	a.mu.Unlock()
	if onDone != nil {
		if err != nil {
			onDone(nil, err)
		} else {
			onDone(&man, nil)
		}
	}
}

func (s *AssistantService) incomingFilePath(name string) string {
	return filepath.Join(s.incomingPath(), name)
}
