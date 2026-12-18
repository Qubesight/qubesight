// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package infraupg

import "strings"

// The front door (gateway) is a PRODUCT image: built from this repository, signed in the patch (patch.ServicePolicy lists it with the strategy "self"), loaded by the
// updater from the patch archive. It is not in deploy/images.lock and the suite has no way to obtain it, so "Update infrastructure" cannot move it. What the suite does
// is show it: a gateway older than the version that introduced a capability the rest of the release relies on is "behind", and the standing notice says so until a patch
// that carries the gateway has been applied (docs/plans/GATEWAY_PATCH_DELIVERY.md).
//
// GatewayMinVersion is the oldest gateway image version the release works with fully: 2.0.141 added GET /_qs/ready, which the cluster's virtual-IP health check asks for.
// Raise it in a release that makes a newer gateway capability mandatory. A gateway whose tag is newer is current even when it is older than the product version: a release
// ships the gateway only when its code changed (scripts/release/edge-images.sh).
const GatewayMinVersion = "2.0.141"

// GatewayState is the probe result for the gateway from the image reference it runs ("docker.io/qubesight/gateway:2.0.118"). An unreadable tag (a digest, a prev- tag) is
// unknown, never behind.
func GatewayState(ref string) State {
	st := State{ID: SvcGateway, Present: true, Target: TargetLabel(SvcGateway)}
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return st
	}
	st.Running = imageTagOf(ref)
	cur, ok1 := ParseImageVersion(ref)
	min, ok2 := ParseVersion(GatewayMinVersion)
	if ok1 && ok2 {
		st.Known, st.Behind = true, cur.Less(min)
	}
	return st
}

func imageTagOf(ref string) string {
	if i := strings.Index(ref, "@"); i >= 0 {
		ref = ref[:i]
	}
	if c, s := strings.LastIndex(ref, ":"), strings.LastIndex(ref, "/"); c > s {
		return ref[c+1:]
	}
	return ""
}
