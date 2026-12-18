// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "regexp"

func compileGoRegexp(p string) (*regexp.Regexp, error) { return regexp.Compile(p) }
