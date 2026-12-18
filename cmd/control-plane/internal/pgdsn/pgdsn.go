// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package pgdsn normalizes the PostgreSQL connection address before handing it to the driver (lib/pq).
//
// In cluster mode (Enterprise: ha_cluster) PostgreSQL is on several servers and the primary changes on takeover. lib/pq supports multiple servers and
// target_session_attrs=read-write only in the key=value form; installations give the DSN in URL form
// (postgres://user:password@h1:5432,h2:15432/db?...). Normalize converts a URL with several comma-separated servers to the equivalent key=value form
// and adds target_session_attrs=read-write and connect_timeout (if not given). A single-server DSN or one that is already key=value
// is returned as is.
package pgdsn

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// Normalize puts the DSN into the form in which the driver understands a multi-server connection; if cluster TLS is on (QUBESIGHT_PG_TLS_CA) it turns the connection
// into TLS that verifies the server with the cluster CA.
func Normalize(dsn string) string {
	return withClusterTLS(normalizeHosts(dsn))
}

func normalizeHosts(dsn string) string {
	s := strings.TrimSpace(dsn)
	lower := strings.ToLower(s)
	if !strings.HasPrefix(lower, "postgres://") && !strings.HasPrefix(lower, "postgresql://") {
		return dsn
	}
	rest := s[strings.Index(s, "://")+3:]
	// userinfo@hosts/db?query -- '@' inside userinfo is escaped (%40); the last '@' is the separator.
	userinfo := ""
	if at := strings.LastIndex(strings.SplitN(rest, "/", 2)[0], "@"); at >= 0 {
		userinfo, rest = rest[:at], rest[at+1:]
	}
	hostPart, path := rest, ""
	if i := strings.IndexAny(rest, "/?"); i >= 0 {
		hostPart, path = rest[:i], rest[i:]
	}
	if !strings.Contains(hostPart, ",") {
		return dsn
	}
	var hosts, ports []string
	for _, hp := range strings.Split(hostPart, ",") {
		hp = strings.TrimSpace(hp)
		if hp == "" {
			continue
		}
		h, p := hp, "5432"
		if i := strings.LastIndex(hp, ":"); i >= 0 && !strings.HasSuffix(hp, "]") {
			h, p = hp[:i], hp[i+1:]
		}
		hosts = append(hosts, strings.Trim(h, "[]"))
		ports = append(ports, p)
	}
	kv := map[string]string{"host": strings.Join(hosts, ","), "port": strings.Join(ports, ",")}
	if userinfo != "" {
		u, p, hasPass := strings.Cut(userinfo, ":")
		if v, err := url.PathUnescape(u); err == nil {
			kv["user"] = v
		}
		if hasPass {
			if v, err := url.PathUnescape(p); err == nil {
				kv["password"] = v
			}
		}
	}
	dbname, query := path, ""
	if i := strings.Index(path, "?"); i >= 0 {
		dbname, query = path[:i], path[i+1:]
	}
	if dbname = strings.TrimPrefix(dbname, "/"); dbname != "" {
		if v, err := url.PathUnescape(dbname); err == nil {
			kv["dbname"] = v
		}
	}
	if q, err := url.ParseQuery(query); err == nil {
		for k, vs := range q {
			if len(vs) > 0 {
				kv[k] = vs[len(vs)-1]
			}
		}
	}
	if _, ok := kv["target_session_attrs"]; !ok {
		kv["target_session_attrs"] = "read-write"
	}
	if _, ok := kv["connect_timeout"]; !ok {
		kv["connect_timeout"] = "5"
	}
	keys := make([]string, 0, len(kv))
	for k := range kv {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+quote(kv[k]))
	}
	return strings.Join(parts, " ")
}

func quote(v string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(v) + "'"
}

// ---- cluster TLS ----

// TLSCAEnv: the cluster CA (base64 PEM). Given to the applications on the full members of the cluster (clusternode.PGTLSCAEnv; when PostgreSQL TLS is on).
const TLSCAEnv = "QUBESIGHT_PG_TLS_CA"

var (
	sslmodeRe = regexp.MustCompile(`(?:^|\s)sslmode\s*=\s*'?([A-Za-z-]+)`)
	caFiles   sync.Map // base64 content -> written file path
)

// withClusterTLS: if QUBESIGHT_PG_TLS_CA is given the CA is written to a file (lib/pq wants a path) and sslmode=verify-ca + sslrootcert is added to the DSN.
// Server name verification is not done (not verify-full): applications may connect to PostgreSQL by container name or node address; any member whose chain
// is signed by the cluster CA is accepted. If verify-ca/verify-full is explicitly requested in the DSN it is left alone. If the CA cannot be read the DSN stays as is
// and it is logged (the connection is not cut; as long as the server also accepts non-TLS connections the old behavior continues).
func withClusterTLS(dsn string) string {
	raw := strings.TrimSpace(os.Getenv(TLSCAEnv))
	if raw == "" || dsn == "" {
		return dsn
	}
	lower := strings.ToLower(dsn)
	isURL := strings.HasPrefix(lower, "postgres://") || strings.HasPrefix(lower, "postgresql://")
	if m := SSLMode(dsn); m == "verify-ca" || m == "verify-full" {
		return dsn
	}
	path, err := caFile(raw)
	if err != nil {
		log.Printf("[pgdsn] could not use the cluster CA (%s), the PostgreSQL connection stays without TLS verification: %v", TLSCAEnv, err)
		return dsn
	}
	if isURL {
		u, err := url.Parse(dsn)
		if err != nil {
			return dsn
		}
		q := u.Query()
		q.Set("sslmode", "verify-ca")
		q.Set("sslrootcert", path)
		u.RawQuery = q.Encode()
		return u.String()
	}
	// key=value: lib/pq uses the last value of the same key
	return dsn + " sslmode=verify-ca sslrootcert=" + quote(path)
}

// SSLMode is the sslmode value in effect in the DSN (lowercase; "" if absent). In the key=value form the driver uses the LAST value of the same key,
// so the last value is read; this way even if Normalize is applied twice TLS is not added a second time.
func SSLMode(dsn string) string {
	lower := strings.ToLower(strings.TrimSpace(dsn))
	if strings.HasPrefix(lower, "postgres://") || strings.HasPrefix(lower, "postgresql://") {
		if u, err := url.Parse(strings.TrimSpace(dsn)); err == nil {
			return strings.ToLower(u.Query().Get("sslmode"))
		}
		return ""
	}
	all := sslmodeRe.FindAllStringSubmatch(dsn, -1)
	if len(all) == 0 {
		return ""
	}
	return strings.ToLower(all[len(all)-1][1])
}

// caFile writes the CA (once) to a temporary directory and returns its path.
func caFile(b64 string) (string, error) {
	if p, ok := caFiles.Load(b64); ok {
		return p.(string), nil
	}
	pemBytes, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return "", err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pemBytes) {
		return "", errInvalidCA
	}
	sum := sha256.Sum256(pemBytes)
	path := filepath.Join(os.TempDir(), "qubesight-pg-ca-"+hex.EncodeToString(sum[:6])+".crt")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, pemBytes, 0o644); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, path); err != nil {
		return "", err
	}
	caFiles.Store(b64, path)
	return path, nil
}

type pgdsnError string

func (e pgdsnError) Error() string { return string(e) }

const errInvalidCA = pgdsnError("PEM sertifikası değil")
