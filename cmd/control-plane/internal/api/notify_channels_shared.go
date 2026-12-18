// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"fmt"

	"github.com/qubesight/control-plane/internal/notify"
)

// notifyAdvancedUnavailable: the advanced notification channels (syslog / CEF, Slack, Teams, PagerDuty) are Enterprise (capability alert_delivery). In the
// Community build creating one answers 403 before the send path, so this error only reaches a row an earlier Enterprise period left behind: nothing is sent.
func notifyAdvancedUnavailable(typ string) error {
	return &notify.PermanentError{Err: fmt.Errorf("the %s notification channel is part of the Enterprise build", typ)}
}
