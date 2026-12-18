// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

import RouteSkeleton from '@/components/shell/RouteSkeleton';

// Route skeleton painted in the same frame as the click (docs/ux/DESIGN_LANGUAGE.md, "respond first, then load").
export default function Loading() {
  return <RouteSkeleton variant="overview" tabs={5} />;
}
