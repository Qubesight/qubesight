// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Shared path of copy buttons: lib/clipboard copyText (execCommand fallback over HTTP) + an error notice on failure.
// The returned value is the real result; the "Copied" indicator is shown only when true is returned.

import { useCallback } from 'react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import { copyText } from '@/lib/clipboard';

export function useCopyText(): (text: string) => Promise<boolean> {
  const { t } = useI18n();
  const toast = useToast();
  return useCallback(
    async (text: string) => {
      const ok = await copyText(text);
      if (!ok) toast(t('i18nExtra.lib.copyFailed'), 'error');
      return ok;
    },
    [t, toast],
  );
}
