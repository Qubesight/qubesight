// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type fakeVectorPrep struct {
	calls   int
	changed bool
	err     error
}

func (f *fakeVectorPrep) PrepareVectorConfig(context.Context) (bool, error) {
	f.calls++
	return f.changed, f.err
}
func (f *fakeVectorPrep) RenderVectorConfig(context.Context) ([]byte, error) {
	return []byte("x"), f.err
}

// updaterWith answers GET /v1/state with the given body (status 200) for the patch admin proxy.
func updaterWith(t *testing.T, state string) *patchAdmin {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/state" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(state))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return &patchAdmin{a: &Assurance{}, base: srv.URL, client: srv.Client(), maxBytes: 1 << 20}
}

func TestPrepareVectorConfigRunsWhenNoPatchRunIsActive(t *testing.T) {
	prep := &fakeVectorPrep{changed: true}
	p := updaterWith(t, `{"installed_version":"2.0.141","last_run":{"state":"succeeded"}}`)
	p.a.vectorPrep = prep
	if err := p.prepareVectorConfig(context.Background()); err != nil || prep.calls != 1 {
		t.Fatalf("err=%v calls=%d: the current rendering must be installed right after the patch run ended", err, prep.calls)
	}
}

func TestPrepareVectorConfigWaitsWhileAPatchRunIsActive(t *testing.T) {
	for _, st := range []string{"running", "rolling_back"} {
		prep := &fakeVectorPrep{}
		p := updaterWith(t, `{"current_run":{"state":"`+st+`"}}`)
		p.a.vectorPrep = prep
		if err := p.prepareVectorConfig(context.Background()); err != nil || prep.calls != 0 {
			t.Fatalf("%s: err=%v calls=%d: while a patch runs the previous copy may still write its rendering back", st, err, prep.calls)
		}
	}
}

func TestPrepareVectorConfigDoesNothingWhenTheUpdaterDoesNotAnswer(t *testing.T) {
	prep := &fakeVectorPrep{}
	p := &patchAdmin{a: &Assurance{vectorPrep: prep}, base: "http://127.0.0.1:1", client: &http.Client{}, maxBytes: 1}
	if err := p.prepareVectorConfig(context.Background()); err != nil || prep.calls != 0 {
		t.Fatalf("err=%v calls=%d", err, prep.calls)
	}
}

func TestPrepareVectorConfigReportsARenderingThatCannotBeMade(t *testing.T) {
	prep := &fakeVectorPrep{err: errors.New("database is not reachable")}
	p := updaterWith(t, `{}`)
	p.a.vectorPrep = prep
	err := p.prepareVectorConfig(context.Background())
	if err == nil {
		t.Fatal("a rendering that fails must be reported to the caller, which refuses the request")
	}
	m := vectorPrepareRefusal(err)
	if !strings.Contains(m.TR, "database is not reachable") || !strings.Contains(m.EN, "nothing was changed") || !strings.Contains(m.TR, "hiçbir şey değiştirilmedi") {
		t.Fatalf("the refusal must name the cause in both languages: %+v", m)
	}
}

func TestPrepareVectorConfigIsANoOpWithoutARenderer(t *testing.T) {
	p := updaterWith(t, `{}`)
	if err := p.prepareVectorConfig(context.Background()); err != nil {
		t.Fatal(err)
	}
	var np *patchAdmin
	if err := np.prepareVectorConfig(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// The grace period of the background loop is unchanged: only the explicit prepare skips it.
func TestTemplateOnlyChangeStillDetectedForTheGrace(t *testing.T) {
	if !templateOnlyChange("off p=abc t=11111111", "off p=abc t=22222222") {
		t.Fatal("a template-only difference is the case the grace period covers")
	}
	if templateOnlyChange("off p=abc t=11111111", "off p=def t=22222222") {
		t.Fatal("a policy change must not wait")
	}
}
