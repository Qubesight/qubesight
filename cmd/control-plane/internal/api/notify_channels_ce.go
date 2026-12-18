// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

import (
	"context"

	"github.com/qubesight/control-plane/internal/notify"
)

// The advanced notification channels (syslog / CEF, Slack, Teams, PagerDuty) are Enterprise (capability alert_delivery); creating one answers 403
// before it gets here, so these bodies only run for a row an earlier Enterprise period left in the database: nothing is sent, the row stays visible.

func advChannelValidate(ch *channelRuntime) error { return notifyAdvancedUnavailable(ch.Type) }

func (s *NotifyService) advSendMachine(ctx context.Context, ch channelRuntime, n notify.Notification) error {
	return notifyAdvancedUnavailable(ch.Type)
}

func (s *NotifyService) advSendChat(ctx context.Context, ch channelRuntime, n notify.Notification) error {
	return notifyAdvancedUnavailable(ch.Type)
}

func (s *NotifyService) advForwardSyslog(cctx context.Context, ch channelRuntime, evs []AuditEvent) (int, error) {
	return 0, notifyAdvancedUnavailable(ch.Type)
}
