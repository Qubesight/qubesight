// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/capabilities"
)

// 2.0.141: Ask AI no longer needs an external provider (it runs on the local model when one is loaded). With neither a provider nor a model the screen
// names both ways out, TR and EN, and the old "does not work with the built-in local model" sentence is gone.
func TestChatUnavailableNamesBothWaysOut(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	svc := NewAssistantService(nil)
	svc.dir = t.TempDir() // a models volume on this node with no model in it
	svc.mc.noAuto = true
	av, _, _ := svc.chatAvailability(context.Background())
	if av.Available || av.Reason != "no_provider" || av.Message == nil {
		t.Fatalf("a setup with neither provider nor model must refuse with no_provider: %+v", av)
	}
	if !strings.Contains(av.Message.EN, "GGUF") || !strings.Contains(av.Message.EN, "provider") || strings.Contains(av.Message.EN, "does not run") {
		t.Fatalf("EN: %q", av.Message.EN)
	}
	if !strings.Contains(av.Message.TR, "GGUF") || !strings.Contains(av.Message.TR, "sağlayıcı") || strings.Contains(av.Message.TR, "çalışmaz") {
		t.Fatalf("TR: %q", av.Message.TR)
	}
}
