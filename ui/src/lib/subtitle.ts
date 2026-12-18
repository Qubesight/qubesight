// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Subtitle rule: under a page/card title at most ONE line, at most 90 characters. Longer
// plain text is shortened at a word boundary and the full text moves to the InfoHint next to the title, so pages comply even before they are individually fixed.
import React from 'react';

export const SUBTITLE_MAX = 90;

export function splitSubtitle(subtitle: React.ReactNode, info?: React.ReactNode): { line: React.ReactNode; hint: React.ReactNode } {
  if (typeof subtitle !== 'string' || subtitle.length <= SUBTITLE_MAX) return { line: subtitle, hint: info };
  const cut = subtitle.slice(0, SUBTITLE_MAX - 1);
  const sp = cut.lastIndexOf(' ');
  const line = `${(sp > 40 ? cut.slice(0, sp) : cut).replace(/[\s,;:.\-–—]+$/, '')}…`;
  return { line, hint: info ?? subtitle };
}
