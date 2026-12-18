// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package buildinfo

// EnterpriseCode is false in a binary compiled without the `ee` build tag: no Enterprise server code is inside, so there is nothing a
// licence could unlock. The Enterprise routes still exist and answer 501 capability_disabled (see internal/api ee route stubs).
const EnterpriseCode = false
