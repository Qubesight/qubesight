// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Published user guide (qubesight.io/docs). A convenience only: installations can be air-gapped, so no screen may depend on the link.
const DOCS_BASE = 'https://qubesight.io/docs/';

/** Absolute guide URL for a path such as "integrations/ingest-tls/". */
export const docsUrl = (path: string): string => DOCS_BASE + path.replace(/^\/+/, '');
