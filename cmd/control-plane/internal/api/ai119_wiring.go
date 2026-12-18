// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"strings"

	"github.com/qubesight/control-plane/internal/directory"
)

// WireAIFeatures (2.0.119): process-level connections of the independently developed AI features. Called once at startup
// (main.go, after the routes are registered):
//   - the "service account" notion of Q&A is tied to the names the account directory marks as service;
//   - the AI center's Ticket counter is tied to the summary of the person tickets (waiting for an answer, asking for attention).
func (a *Assurance) WireAIFeatures() {
	SetServiceAccountLister(ServiceAccountFunc(func(ctx context.Context) ([]string, error) {
		if a.Directory == nil {
			return nil, directory.ErrNoDB
		}
		accs, err := a.Directory.All(ctx)
		if err != nil {
			return nil, err
		}
		var names []string
		for _, ac := range accs {
			if ac.Kind == directory.KindService && strings.TrimSpace(ac.DBUser) != "" {
				names = append(names, ac.DBUser)
			}
		}
		return names, nil
	}))
	a.wireTicketHub()
}
