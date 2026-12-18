// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build qs_testlicense

package license

import (
	"crypto/ed25519"
	"encoding/base64"
	"log"
	"os"
	"strings"

	"github.com/qubesight/control-plane/internal/releasekeys"
)

// End-to-end test hook: license files signed with QUBESIGHT_TEST_LICENSE_PUB (a base64 Ed25519 public key) are also accepted. This file is
// built only with `go build -tags qs_testlicense`; production builds never pass this tag (Dockerfile/Makefile/release script).
func init() {
	testLicenseKeys = func() []releasekeys.Key {
		v := strings.TrimSpace(os.Getenv("QUBESIGHT_TEST_LICENSE_PUB"))
		raw, err := base64.StdEncoding.DecodeString(v)
		if v == "" || err != nil || len(raw) != ed25519.PublicKeySize {
			return nil
		}
		pub := ed25519.PublicKey(raw)
		log.Printf("[license] WARNING: test build (qs_testlicense): the test license key %s is treated as trusted", releasekeys.ID(pub))
		return []releasekeys.Key{{Name: "e2e-test-license", ID: releasekeys.ID(pub), Pub: pub}}
	}
}
