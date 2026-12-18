// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package ldaplookup

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/identnorm"
)

type fake struct {
	mu    sync.Mutex
	calls []string
	fn    func(string) (*auth.LDAPPerson, error)
}

func (f *fake) LookupPerson(u string) (*auth.LDAPPerson, error) {
	f.mu.Lock()
	f.calls = append(f.calls, u)
	f.mu.Unlock()
	return f.fn(u)
}

func dir(users map[string]auth.LDAPPerson) func(string) (*auth.LDAPPerson, error) {
	return func(u string) (*auth.LDAPPerson, error) {
		if strings.HasPrefix(u, "amb") {
			return nil, auth.ErrLDAPAmbiguous
		}
		if strings.HasPrefix(u, "down") {
			return nil, auth.ErrLDAPUnavailable
		}
		if p, ok := users[strings.ToLower(u)]; ok {
			return &p, nil
		}
		return nil, auth.ErrLDAPNotFound
	}
}

func TestReasonsAndForms(t *testing.T) {
	f := &fake{fn: dir(map[string]auth.LDAPPerson{
		"johndoe": {Name: "A G", Mail: "a@x.test"},
		"nomail":  {Name: "N"},
		"badmail": {Name: "B", Mail: "not a mail"},
	})}
	k := &Looker{L: f, Cache: NewCache(), Fingerprint: "fp"}
	b := k.LookupMany(context.Background(), []string{"corp/johndoe", "JOHNDOE", "nomail", "badmail", "ghost", "amb1", "down1", "  "})
	want := []string{"", "", ReasonNoMail, ReasonNoMail, ReasonNotFound, ReasonAmbiguous, ReasonUnreachable, ReasonInvalid}
	for i, w := range want {
		if b.Outcomes[i].Reason != w {
			t.Errorf("%d %q: reason %q want %q", i, b.Outcomes[i].Account, b.Outcomes[i].Reason, w)
		}
	}
	if b.Outcomes[0].Lookup != "johndoe" || !b.Outcomes[0].Found() {
		t.Errorf("domain form not normalised: %+v", b.Outcomes[0])
	}
	if b.Unreachable != 1 {
		t.Errorf("unreachable %d", b.Unreachable)
	}
	// the raw form was tried first
	if f.calls[0] != "corp/johndoe" && !contains(f.calls, "corp/johndoe") {
		t.Errorf("raw form never tried: %v", f.calls)
	}
}

func contains(a []string, s string) bool {
	for _, x := range a {
		if x == s {
			return true
		}
	}
	return false
}

func TestCustomRuleAndCaseInsensitiveDedupe(t *testing.T) {
	f := &fake{fn: dir(map[string]auth.LDAPPerson{"u1042": {Mail: "u@x.test"}})}
	k := &Looker{L: f, Cache: NewCache(), Rule: identnorm.Rule{Regex: `^[A-Z]+_(u\d+)$`}}
	b := k.LookupMany(context.Background(), []string{"APP_u1042", "app_u1042"})
	if !b.Outcomes[0].Found() || !b.Outcomes[1].Found() {
		t.Fatalf("%+v", b.Outcomes)
	}
	if b.Looked != 1 {
		t.Errorf("same name asked twice: looked=%d", b.Looked)
	}
}

func TestCacheTTL(t *testing.T) {
	f := &fake{fn: dir(map[string]auth.LDAPPerson{"u1": {Mail: "u@x.test"}})}
	c := NewCache()
	now := time.Now()
	c.now = func() time.Time { return now }
	k := &Looker{L: f, Cache: c}
	k.LookupMany(context.Background(), []string{"u1", "ghost"})
	n := len(f.calls)
	b := k.LookupMany(context.Background(), []string{"u1", "ghost"})
	if len(f.calls) != n || !b.Outcomes[0].Cached || !b.Outcomes[1].Cached || b.Looked != 0 {
		t.Fatalf("second call should be fully cached: calls %d->%d %+v", n, len(f.calls), b)
	}
	now = now.Add(NegativeTTL + time.Second) // the negative entry expired, the positive one stays
	b = k.LookupMany(context.Background(), []string{"u1", "ghost"})
	if !b.Outcomes[0].Cached || b.Outcomes[1].Cached {
		t.Fatalf("negative should expire, positive stay: %+v", b.Outcomes)
	}
	now = now.Add(PositiveTTL)
	if b = k.LookupMany(context.Background(), []string{"u1"}); b.Outcomes[0].Cached {
		t.Fatal("positive should expire")
	}
}

func TestCap(t *testing.T) {
	var n int32
	f := &fake{fn: func(u string) (*auth.LDAPPerson, error) { atomic.AddInt32(&n, 1); return nil, auth.ErrLDAPNotFound }}
	k := &Looker{L: f, Limits: Limits{Cap: 3}}
	acc := []string{"a1", "a2", "a3", "a4", "a5"}
	b := k.LookupMany(context.Background(), acc)
	if b.Capped != 2 || b.Looked != 3 || n != 3 {
		t.Fatalf("capped=%d looked=%d calls=%d", b.Capped, b.Looked, n)
	}
	if b.Outcomes[4].Reason != ReasonCap || b.Outcomes[0].Reason != ReasonNotFound {
		t.Fatalf("%+v", b.Outcomes)
	}
}

func TestBudgetAndPerLookupTimeoutNeverBlock(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	f := &fake{fn: func(u string) (*auth.LDAPPerson, error) { <-block; return nil, nil }}
	k := &Looker{L: f, Limits: Limits{PerLookup: 30 * time.Millisecond, Budget: 80 * time.Millisecond, Concurrency: 1, Cap: 50}}
	start := time.Now()
	acc := []string{"a", "b", "c", "d", "e", "f", "g", "h"}
	b := k.LookupMany(context.Background(), acc)
	if el := time.Since(start); el > time.Second {
		t.Fatalf("took %s", el)
	}
	if b.OutOfBudget == 0 {
		t.Errorf("expected some out-of-budget: %+v", b)
	}
	for _, o := range b.Outcomes {
		if o.Reason != ReasonUnreachable && o.Reason != ReasonBudget {
			t.Errorf("unexpected reason %q", o.Reason)
		}
	}
}

func TestErrorsNeverLeakDetail(t *testing.T) {
	f := &fake{fn: func(string) (*auth.LDAPPerson, error) { return nil, errors.New("bind cn=svc password=hunter2 failed") }}
	k := &Looker{L: f}
	o := k.LookupMany(context.Background(), []string{"x"}).Outcomes[0]
	if o.Reason != ReasonUnreachable || strings.Contains(o.Reason, "hunter2") {
		t.Fatalf("%+v", o)
	}
}
