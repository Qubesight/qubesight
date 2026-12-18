// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import "testing"

func envOf(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

// 2.0.141: an installation with a PostgreSQL setting does not fall back to the in-memory store when PostgreSQL is unreachable (the lab 14 December incident).
func TestMetadataFailClosed(t *testing.T) {
	composeEnv := map[string]string{ // docker-compose.yml control-plane environment: ENVIRONMENT empty
		"POSTGRES_HOST": "metadata-db", "POSTGRES_RUNTIME_PASSWORD_FILE": "/run/secrets/metadata_db_app_password", "ENVIRONMENT": "",
	}
	cases := []struct {
		name string
		env  map[string]string
		want bool
	}{
		{"compose kurulumu (ENVIRONMENT boş, PostgreSQL ayarlı)", composeEnv, true},
		{"yalnız DSN", map[string]string{"POSTGRES_METADATA_DSN": "postgres://x"}, true},
		{"yalnız admin DSN", map[string]string{"POSTGRES_ADMIN_DSN": "postgres://x"}, true},
		{"yalnız parola dosyası (çözümleme hatası olsa da)", map[string]string{"POSTGRES_PASSWORD_FILE": "/nope"}, true},
		{"PostgreSQL ayarı hiç yok (yerel go run)", map[string]string{}, false},
		{"yalnız boşluk değeri ayar sayılmaz", map[string]string{"POSTGRES_HOST": "  "}, false},
		{"üretim", map[string]string{"ENVIRONMENT": "production"}, true},
		{"DEPLOYMENT_ENV üretim", map[string]string{"DEPLOYMENT_ENV": "production"}, true},
		{"REQUIRE_POSTGRES", map[string]string{"REQUIRE_POSTGRES": "true"}, true},
		{"açık geliştirme seçimi, ayar var", map[string]string{"POSTGRES_HOST": "h", envAllowMemoryMetadata: "true"}, false},
		{"açık seçim yalnız tam 'true'", map[string]string{"POSTGRES_HOST": "h", envAllowMemoryMetadata: "1"}, true},
		{"açık seçim üretimi gevşetmez", map[string]string{"ENVIRONMENT": "production", "POSTGRES_HOST": "h", envAllowMemoryMetadata: "true"}, true},
		{"açık seçim REQUIRE_POSTGRES'i gevşetmez", map[string]string{"REQUIRE_POSTGRES": "true", envAllowMemoryMetadata: "true"}, true},
	}
	for _, c := range cases {
		if got := metadataFailClosed(envOf(c.env)); got != c.want {
			t.Errorf("%s: metadataFailClosed = %v, beklenen %v", c.name, got, c.want)
		}
	}
}
