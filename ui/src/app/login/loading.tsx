// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Frame shown while the login route loads (e.g. when "/" is opened signed out and redirected to /login): instead of the root loading.tsx full-page skeleton, the login
// page's OWN layout (left showcase panel + right column, same dimensions). It is empty inside; the card and text are added in place when they arrive, so nothing shifts.
export default function LoginLoading() {
  return (
    <div className="min-h-screen w-full flex bg-background" aria-hidden="true" data-testid="login-frame">
      <div className="hidden min-h-screen flex-1 bg-[#0a0d12] lg:block" />
      <div className="w-full lg:w-[480px] xl:w-[540px] lg:shrink-0" />
    </div>
  );
}
