// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"os"
	"strings"
)

// personTicketBaseURL is the base of the mail link: the public address in the Assurance Center setting, otherwise QUBESIGHT_PUBLIC_URL.
func (a *Assurance) personTicketBaseURL(ctx context.Context) string {
	if a.Ignore != nil {
		if set, err := a.Ignore.store.settings(ctx); err == nil {
			return a.Ignore.baseURL(set)
		}
		return a.Ignore.publicURL()
	}
	return strings.TrimRight(strings.TrimSpace(os.Getenv("QUBESIGHT_PUBLIC_URL")), "/")
}

// alertEvidenceAccount: the database account and server an alert's evidence names (empty user: the evidence has none). The application-account
// mark (service_mark.go, Community) and the Enterprise person-ticket evidence rows (alertEvidenceRows) read the account the same way.
func alertEvidenceAccount(al Alert) (user, server string) {
	ev := al.Evidence
	if ev == nil {
		ev = map[string]any{}
	}
	return evString(ev, "user", "sample_user", "users", "db_user"), evString(ev, "asset", "assets", "server")
}

func evString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		switch v := m[k].(type) {
		case string:
			if s := strings.TrimSpace(v); s != "" {
				return s
			}
		case []any:
			for _, x := range v {
				if s, ok := x.(string); ok && strings.TrimSpace(s) != "" {
					return strings.TrimSpace(s)
				}
			}
		case []string:
			for _, s := range v {
				if strings.TrimSpace(s) != "" {
					return strings.TrimSpace(s)
				}
			}
		}
	}
	return ""
}

// ---- Community-side seams for the Enterprise orchestration families (agents, automations, flows, person tickets) ----
//
// Community code (the application-account mark, the AI hub, the health checks) reads a few things the Enterprise orchestration code owns.
// It does so through the narrow interfaces below; orchestration_ee.go (Enterprise build) implements them, orchestration_ce.go answers "nothing
// there" in the Community build. Nothing else in Community code names an orchestration type.

// serviceAccountRef: one (account, server) pair whose person mapping is still open.
type serviceAccountRef struct{ DBUser, Server string }

// serviceAccountItems: the automation items and tickets that a newly marked application account settles. nil: no automation code (Community build).
type serviceAccountItems interface {
	UnresolvedAccounts(ctx context.Context) ([]serviceAccountRef, error)
	FallbackOnlyTickets(ctx context.Context, dbUser, server string) ([]string, error)
	MarkTicketItemsServiceAccount(ctx context.Context, ticketID string) error
	ExcludeServiceItems(ctx context.Context, dbUser, server string) (int, error)
}

// serviceMarkTickets: what the application-account mark does with a person ticket (look up its account, close it, leave a note).
// nil: no ticket service (Community build).
type serviceMarkTickets interface {
	Account(ctx context.Context, id string) (dbUser, server string, err error)
	CloseAppAccount(ctx context.Context, id, actor string) error
	AddNote(ctx context.Context, id, text, actor string) error
}
