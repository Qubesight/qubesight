// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

import type { Metadata } from 'next';

// The token in the ticket reply link is in the address bar: the page sends no Referer to external sites and is kept out of search engines.
export const metadata: Metadata = {
  title: 'QubeSight',
  referrer: 'no-referrer',
  robots: { index: false, follow: false },
};

export default function ReplyLinkLayout({ children }: { children: React.ReactNode }) {
  return children;
}
