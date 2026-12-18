// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package buildinfo tells whether this binary is an OFFICIAL build (release script / official image build) or a SOURCE build.
//
// Type is stamped by the linker, only in release builds:
//
//	-X github.com/qubesight/control-plane/internal/buildinfo.Type=official
//
// and is "source" otherwise. It is a LABEL for UI and updater policy (licence screen, "switch to the official build", support bundle), NOT a
// trust boundary: anyone can stamp "official" into their own build and gains nothing, because what an install trusts is the package
// signature (internal/patch) and a licence key, never this value.
package buildinfo

// Type is "official" or "source" (default).
var Type = "source"

// Official reports whether this binary was stamped as an official build.
func Official() bool { return Type == "official" }

// Label returns the normalised build type: "official" or "source" (anything unknown counts as source).
func Label() string {
	if Official() {
		return "official"
	}
	return "source"
}

// CodeEdition names the code compiled into this binary: "enterprise" (built with -tags ee) or "community". It says nothing about the licence:
// an Enterprise-code binary without a valid licence still behaves as Community (internal/capabilities).
func CodeEdition() string {
	if EnterpriseCode {
		return "enterprise"
	}
	return "community"
}
