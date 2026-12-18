// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

import (
	"context"
	"errors"
)

// The Community build has no cloud ingest sources (Enterprise), so there is nothing to read a retention from.
type noRetentionReader struct{}

var errNoCloudSources = errors.New("cloud ingest sources are an Enterprise feature")

func (noRetentionReader) Kinesis(ctx context.Context, s endSource) (int, error) {
	return 0, errNoCloudSources
}
func (noRetentionReader) LogGroups(ctx context.Context, s endSource) (int, error) {
	return 0, errNoCloudSources
}

func newRetentionReader() retentionReader { return noRetentionReader{} }

func awsAccessDenied(err error) bool { return false }
