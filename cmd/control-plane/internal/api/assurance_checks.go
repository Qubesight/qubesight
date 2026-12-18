// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"fmt"
	"time"
)

// AssuranceCheck is a single check item on the evidence screens (backup, DR, evidence bundle).
type AssuranceCheck struct {
	Key      string `json:"key"`
	Status   string `json:"status"` // pass | warn | fail | info
	Title    Loc    `json:"title"`
	Detail   Loc    `json:"detail"`
	Evidence any    `json:"evidence,omitempty"`
}

// chReady says the ClickHouse connection is established.
func (a *Assurance) chReady() bool {
	return a.GM != nil && a.GM.Repo != nil && a.GM.Repo.Conn != nil
}

// roundDur writes the elapsed time in a short Turkish form.
func roundDur(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "<1 dk"
	case d < time.Hour:
		return fmt.Sprintf("%d dk", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d sa", int(d.Hours()))
	}
	return fmt.Sprintf("%d gün", int(d.Hours()/24))
}

// roundDurEN is the English counterpart of roundDur: "dk/sa/gün" must not appear in English texts.
func roundDurEN(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "<1 min"
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h", int(d.Hours()))
	}
	return fmt.Sprintf("%d d", int(d.Hours()/24))
}

// orStr returns the default if empty.
func orStr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
