// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package brokerreport

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

type rpkFake struct {
	val    string
	getErr error
	setErr error
	stick  bool
	calls  []string
}

func (f *rpkFake) run(_ context.Context, argv ...string) (string, error) {
	c := strings.Join(argv, " ")
	f.calls = append(f.calls, c)
	switch c {
	case "rpk cluster config get enable_metrics_reporter":
		return f.val + "\n", f.getErr
	case "rpk cluster config set enable_metrics_reporter false":
		if f.setErr != nil {
			return "", f.setErr
		}
		if !f.stick {
			f.val = "false"
		}
		return "Successfully updated configuration. New configuration version is 3.\n", nil
	}
	return "", fmt.Errorf("unexpected command %q", c)
}

func TestEnsureDecisions(t *testing.T) {
	cases := []struct {
		name      string
		f         rpkFake
		state     string
		changed   bool
		wantCalls int
		next      time.Duration
	}{
		{"already false", rpkFake{val: "false"}, StateOff, false, 1, Every},
		{"true is switched off", rpkFake{val: "true"}, StateOff, true, 3, Every},
		{"unexpected answer", rpkFake{val: "maybe"}, StateError, false, 1, RetryErr},
		{"get fails", rpkFake{getErr: errors.New("connection refused")}, StateUnreachable, false, 1, Retry},
		{"property absent", rpkFake{getErr: errors.New(`property "enable_metrics_reporter" not found`)}, StateAbsent, false, 1, Every},
		{"write refused", rpkFake{val: "true", setErr: errors.New("403")}, StateError, false, 2, RetryErr},
		{"write does not take", rpkFake{val: "true", stick: true}, StateError, false, 3, RetryErr},
	}
	for _, c := range cases {
		f := c.f
		o := Ensure(context.Background(), f.run)
		if o.State != c.state || o.Changed != c.changed || o.Next != c.next || len(f.calls) != c.wantCalls {
			t.Errorf("%s: outcome %+v calls %v", c.name, o, f.calls)
		}
		for _, call := range f.calls {
			if !strings.Contains(call, Property) {
				t.Errorf("%s: a command touched something else: %s", c.name, call)
			}
		}
	}
}

func TestTrackerLogsOncePerState(t *testing.T) {
	var logs []string
	tr := &Tracker{Prefix: "[x]", Logf: func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }}
	if tr.View().State != StateUnknown {
		t.Fatal("unknown before the first round")
	}
	now := time.Now()
	for i := 0; i < 4; i++ {
		tr.Record(Outcome{State: StateUnreachable, Detail: "refused"}, now)
	}
	tr.Record(Outcome{State: StateOff, Changed: true}, now)
	tr.Record(Outcome{State: StateOff}, now.Add(time.Hour))
	if len(logs) != 2 {
		t.Fatalf("logs = %v", logs)
	}
	if v := tr.View(); v.State != StateOff || !v.Changed || v.Detail != "" {
		t.Fatalf("view = %+v", v)
	}
}
