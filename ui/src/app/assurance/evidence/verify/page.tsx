// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import { useEffect } from 'react';
import { useRouter, useSearchParams } from 'next/navigation';
import { WithSuspense } from '@/components/assurance/shared';

// The query-style verification address (/assurance/evidence/verify?id=<sha>) redirects to the path style (/assurance/evidence/verify/<sha>).
function Inner() {
  const router = useRouter();
  const id = (useSearchParams().get('id') || '').trim().toLowerCase();
  useEffect(() => {
    router.replace(id ? `/assurance/evidence/verify/${encodeURIComponent(id)}` : '/assurance');
  }, [id, router]);
  return null;
}

export default function EvidenceVerifyQueryPage() {
  return (
    <WithSuspense>
      <Inner />
    </WithSuspense>
  );
}
