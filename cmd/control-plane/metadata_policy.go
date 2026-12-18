// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"os"
	"strings"
)

// Opening policy of the PostgreSQL metadata store (2.0.141): a real installation NEVER serves with an in-memory store.
//
// Lab, 14 December: after a power cut the control-plane could not yet reach PostgreSQL, fell back to the in-memory store that is the "development fallback",
// never retried, and the container health stayed green; on this node, which held the cluster virtual IP, nobody could sign in for 25 minutes.
// The rule lives in code (it does not require adding an environment variable): a patch only changes the binary/image, the .env and compose file of existing installations
// stay the same. If a PostgreSQL setting exists but PostgreSQL is unreachable the process exits with an error; the container engine (restart: unless-stopped) restarts it.
// The worker behaves the same way (it retries/exits when PostgreSQL is unreachable).

// envAllowMemoryMetadata is the EXPLICIT choice that allows continuing with the in-memory store in local development when PostgreSQL is configured but unreachable.
// No install script, compose file or template writes it.
const envAllowMemoryMetadata = "QUBESIGHT_ALLOW_MEMORY_METADATA"

// pgConfiguredInEnv says whether the environment has a PostgreSQL setting (a DSN or one of the host/password settings). It counts as "configured" even if the setting resolution
// (DefaultMetadataConfig) fails: an installation whose password file is not yet mounted must not fall back to the in-memory store either.
func pgConfiguredInEnv(getenv func(string) string) bool {
	for _, key := range []string{"POSTGRES_HOST", "POSTGRES_PASSWORD_FILE", "POSTGRES_PASSWORD", "POSTGRES_RUNTIME_PASSWORD_FILE", "POSTGRES_METADATA_DSN", "POSTGRES_ADMIN_DSN"} {
		if strings.TrimSpace(getenv(key)) != "" {
			return true
		}
	}
	return false
}

// metadataFailClosed says whether the process exits with an error when PostgreSQL cannot be reached: when in a production environment, with REQUIRE_POSTGRES=true or
// when a PostgreSQL setting exists (unless a developer explicitly asks otherwise with QUBESIGHT_ALLOW_MEMORY_METADATA=true).
func metadataFailClosed(getenv func(string) string) bool {
	if getenv("ENVIRONMENT") == "production" || getenv("DEPLOYMENT_ENV") == "production" || getenv("REQUIRE_POSTGRES") == "true" {
		return true
	}
	return pgConfiguredInEnv(getenv) && getenv(envAllowMemoryMetadata) != "true"
}

func osGetenv(k string) string { return os.Getenv(k) }
