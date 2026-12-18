// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"strings"

	"github.com/qubesight/control-plane/internal/directory"
)

// 2.0.139: when an account is identified as an application (service) account
//  1. the items awaiting mapping (automation_items, decision "unresolved") become "excluded / service_account": since the "Awaiting mapping" list, the tab badge,
//     the Decision Centre row and the Orchestration summary are all read from these items, the row and all the counters drop together;
//  2. tickets opened ONLY because the mapping was missing (opened by automation, all its items belong to this account and the reason is "fallback_recipient": the person
//     was not found, it went to the fallback recipient) are closed. A ticket that went to a real person, opened from an alarm/report/manually or from a finding, is NOT touched.
// The same function also runs as a "one-time reconciliation" (while the list is loaded / the counter is read): if the mark was given in an old version or from the account directory
// the user does not have to mark again. Running again is harmless.

// ticketClosedAppAccount is the ticket's closure reason code; the UI translates it in the selected language (TR: "DB kullanıcısı uygulama hesabı olarak belirlendi",
// EN: "DB user was identified as an application account").
const ticketClosedAppAccount = "app_account"

// serviceApplyResult is the result of applying to an account.
type serviceApplyResult struct {
	Items   int      `json:"items"`
	Tickets []string `json:"tickets"`
}

func (a *Assurance) applyServiceAccount(ctx context.Context, st serviceAccountItems, dbUser, server, actor string) (serviceApplyResult, error) {
	var res serviceApplyResult
	dbUser, server = strings.TrimSpace(dbUser), strings.TrimSpace(server)
	if dbUser == "" || st == nil {
		return res, nil
	}
	ids, err := st.FallbackOnlyTickets(ctx, dbUser, server)
	if err != nil {
		return res, err
	}
	if tk := a.serviceMarkTickets(); tk != nil {
		for _, id := range ids {
			if err := tk.CloseAppAccount(ctx, id, actor); err != nil {
				continue // closed or missing: skip
			}
			_ = st.MarkTicketItemsServiceAccount(ctx, id)
			res.Tickets = append(res.Tickets, id)
			a.auditSystem(actor, "person_ticket_closed_app_account", "person_ticket", id, map[string]any{"db_user": dbUser, "server": server, "reason": ticketClosedAppAccount})
		}
	}
	n, err := st.ExcludeServiceItems(ctx, dbUser, server)
	res.Items = n
	if res.Items > 0 || len(res.Tickets) > 0 {
		invalidateDecisionCounters()
	}
	return res, err
}

// reconcileServiceMapping applies to the accounts awaiting mapping the ones the directory now says are "application account" (actor: "system").
func (a *Assurance) reconcileServiceMapping(ctx context.Context, st serviceAccountItems) {
	if a == nil || a.Directory == nil || st == nil {
		return
	}
	accts, err := st.UnresolvedAccounts(ctx)
	if err != nil || len(accts) == 0 {
		return
	}
	qs := make([]directory.Query, len(accts))
	for i, u := range accts {
		qs[i] = directory.Query{DBUser: u.DBUser, Server: u.Server}
	}
	res, err := a.Directory.ResolveMany(ctx, qs)
	if err != nil || len(res) != len(accts) {
		return
	}
	for i, r := range res {
		if r.Reason == directory.ReasonService {
			_, _ = a.applyServiceAccount(ctx, st, accts[i].DBUser, accts[i].Server, "system")
		}
	}
}

func (a *Assurance) auditSystem(actor, action, targetType, targetID string, details map[string]any) {
	if a == nil || a.Audit == nil {
		return
	}
	a.Audit.Enqueue(AuditEvent{Category: AuditCatAccount, Action: action, Outcome: "success", Severity: "info", Actor: actor, ActorRole: "user", AuthMethod: "session",
		TargetType: targetType, TargetID: targetID, Details: details})
}
