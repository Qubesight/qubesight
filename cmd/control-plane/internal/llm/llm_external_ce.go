// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package llm

import (
	"fmt"
	"net/http"
)

// The external protocol clients (OpenAI, Mistral, Azure OpenAI / AI Foundry, Anthropic, Gemini, Amazon Bedrock) are Enterprise (capability
// external_llm). The Community build speaks only to a local model: the OpenAI-compatible protocol with an own base address (Custom, Ollama).
func buildExternal(cfg Config, hc *http.Client, need func(bool, string) error) (Provider, error) {
	return nil, fmt.Errorf("%w: %s is an external provider (Enterprise build)", ErrConfig, cfg.Kind)
}
