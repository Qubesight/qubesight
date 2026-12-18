// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

import React from 'react';

/** Object or account name that may wrap only after a separator (`. : _ /`), never in the middle of a word part. */
export default function BreakableName({ text }: { text: string }) {
  const parts = text.split(/(?<=[.:_/])/);
  return (
    <>
      {parts.map((p, i) => (
        <React.Fragment key={i}>
          {p}
          {i < parts.length - 1 && <wbr />}
        </React.Fragment>
      ))}
    </>
  );
}
