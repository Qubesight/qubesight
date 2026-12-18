// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// The local model as the pickers and notices see it (2.0.141): the product ships no model, so "Local model" is only offered when one is loaded.
// One cached read of the assistant status and of the chat status's context figures (shared by every picker on the page).

import { useApi } from '@/components/assurance/shared';
import { ASSISTANT_URL, localModelInfo, type LocalModelInfo } from '@/lib/localModel';
import { useLocalChatContext } from '@/lib/aiChat';

export function useLocalModel(): LocalModelInfo {
  const api = useApi<{ model_file?: boolean; model_name?: string; active_model?: { name?: string } | null; model_check?: { tokens_per_second?: number; running?: boolean } | null }>(ASSISTANT_URL, 0);
  const ctx = useLocalChatContext();
  const info = localModelInfo(api.data);
  // The context the server reports cannot hold one question with a tool call: the local model is not usable WITH tools (without tools it still is).
  const block = ctx && ctx.context_ok === false ? ctx.context_message : undefined;
  return block ? { ...info, toolsBlocked: block } : info;
}
