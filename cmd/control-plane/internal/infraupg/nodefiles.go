// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package infraupg

import (
	"archive/tar"
	"compress/gzip"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ---- the compose file of an installed node ----

// ErrImageNotLiteral: the service's image line is not a plain reference (it is a ${VAR} expression, or the line is missing).
var ErrImageNotLiteral = errors.New("the image line of the service is not a literal reference")

var composeImageRe = regexp.MustCompile(`^(\s+image:\s*)("?)([^\s"#]+)("?)(\s*(#.*)?)$`)

// ComposeServiceImage returns the image reference written in the compose file for a service ("" and ErrImageNotLiteral when it is not a literal).
func ComposeServiceImage(compose, service string) (string, error) {
	_, ref, err := findServiceImageLine(compose, service)
	return ref, err
}

// findServiceImageLine locates `image:` inside `services: <service>:` by indentation (the compose files of the product are plain block YAML written by
// install.sh, the stack copy or the cluster renderer). It returns the line index and the reference.
func findServiceImageLine(compose, service string) (int, string, error) {
	lines := strings.Split(compose, "\n")
	inServices, svcIndent, inSvc := false, -1, false
	for i, l := range lines {
		trim := strings.TrimSpace(l)
		if trim == "" || strings.HasPrefix(trim, "#") {
			continue
		}
		indent := len(l) - len(strings.TrimLeft(l, " "))
		if indent == 0 {
			inServices = trim == "services:"
			inSvc = false
			continue
		}
		if !inServices {
			continue
		}
		if svcIndent < 0 {
			svcIndent = indent
		}
		if indent == svcIndent {
			inSvc = strings.TrimSuffix(trim, ":") == service && strings.HasSuffix(trim, ":")
			continue
		}
		if inSvc && indent == svcIndent+2 {
			if m := composeImageRe.FindStringSubmatch(l); m != nil {
				ref := m[3]
				if strings.Contains(ref, "${") || strings.Contains(ref, "$(") {
					return i, "", ErrImageNotLiteral
				}
				return i, ref, nil
			}
		}
	}
	return -1, "", ErrImageNotLiteral
}

// SetComposeServiceImage replaces the image reference of one service in a compose file and nothing else (comments and every other line stay
// byte-identical). It returns the new text and the previous reference.
func SetComposeServiceImage(compose, service, ref string) (string, string, error) {
	if !validImageRef(ref) {
		return "", "", fmt.Errorf("image reference %q is not valid", ref)
	}
	i, old, err := findServiceImageLine(compose, service)
	if err != nil {
		return "", "", err
	}
	lines := strings.Split(compose, "\n")
	m := composeImageRe.FindStringSubmatch(lines[i])
	lines[i] = m[1] + m[2] + ref + m[4] + m[5]
	return strings.Join(lines, "\n"), old, nil
}

var imageRefRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._/:-]*(@sha256:[0-9a-f]{64})?$`)

func validImageRef(ref string) bool { return len(ref) <= 255 && imageRefRe.MatchString(ref) }

// ---- the image tar of an offline node ----

// ReadTarImageID returns the image ID (config digest, "sha256:...") of a `docker save` / `podman save` archive (docker-archive or OCI layout) without
// loading it. The ID of a single-image archive is the digest of its config blob.
func ReadTarImageID(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	r, err := maybeGunzip(f)
	if err != nil {
		return "", fmt.Errorf("the archive could not be read: %w", err)
	}
	return readTarImageID(r)
}

// maybeGunzip returns the plain tar stream of an archive that is a tar or a gzipped tar (the images/*.tar.gz of the offline package are accepted as they are).
func maybeGunzip(f *os.File) (io.Reader, error) {
	var magic [2]byte
	n, _ := io.ReadFull(f, magic[:])
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	if n == 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		return gzip.NewReader(f)
	}
	return f, nil
}

func readTarImageID(r io.Reader) (string, error) {
	tr := tar.NewReader(r)
	var manifest, index []byte
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", fmt.Errorf("the archive could not be read: %w", err)
		}
		switch strings.TrimPrefix(h.Name, "./") {
		case "manifest.json":
			if manifest, err = io.ReadAll(io.LimitReader(tr, 4<<20)); err != nil {
				return "", err
			}
		case "index.json":
			if index, err = io.ReadAll(io.LimitReader(tr, 4<<20)); err != nil {
				return "", err
			}
		}
		if manifest != nil {
			break
		}
	}
	if manifest != nil {
		var m []struct {
			Config string `json:"Config"`
		}
		if err := json.Unmarshal(manifest, &m); err != nil || len(m) != 1 {
			return "", errors.New("the archive must hold exactly one image")
		}
		c := strings.TrimPrefix(m[0].Config, "blobs/sha256/") // OCI-style docker archive: the config is a blob named by its digest
		c = strings.TrimSuffix(c, ".json")                    // docker-archive: <digest>.json
		if len(c) == 64 {
			return "sha256:" + c, nil
		}
		return "", errors.New("the image configuration in the archive has no digest name")
	}
	if index != nil {
		return "", errors.New("OCI index archives are not supported: save the image with `docker save`")
	}
	return "", errors.New("not an image archive (no manifest.json)")
}

// ---- host facts ----

// HasAVX2 reports whether /proc/cpuinfo lists the avx2 flag (every core of a homogeneous machine has it; the first flags line decides).
func HasAVX2(cpuinfo string) (has, known bool) {
	for _, l := range strings.Split(cpuinfo, "\n") {
		if strings.HasPrefix(l, "flags") || strings.HasPrefix(l, "Features") {
			for _, f := range strings.Fields(l) {
				if f == "avx2" {
					return true, true
				}
			}
			return false, strings.HasPrefix(l, "flags")
		}
	}
	return false, false
}

// ParseDF reads the last line of `df -Pk <path>`: total and available bytes.
func ParseDF(out string) (total, free uint64, ok bool) {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) < 2 {
		return 0, 0, false
	}
	f := strings.Fields(lines[len(lines)-1])
	if len(f) < 4 {
		return 0, 0, false
	}
	t, e1 := strconv.ParseUint(f[1], 10, 64)
	a, e2 := strconv.ParseUint(f[3], 10, 64)
	if e1 != nil || e2 != nil {
		return 0, 0, false
	}
	return t << 10, a << 10, true
}

// ---- host-side helpers shared by the single-node update service ----

// SameImageID compares two image content IDs ("sha256:<hex>", with or without the prefix).
func SameImageID(a, b string) bool {
	a, b = strings.TrimPrefix(strings.TrimSpace(a), "sha256:"), strings.TrimPrefix(strings.TrimSpace(b), "sha256:")
	return a != "" && a == b
}

// RandomHex returns 2n lowercase hex characters (canary table names).
func RandomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%016x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// BackupFiles copies every existing file to <file>.qs-prev (an absent file removes a stale backup, so that a restore of a file that did not exist
// removes the new one again).
func BackupFiles(paths []string) error {
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if errors.Is(err, os.ErrNotExist) {
			_ = os.Remove(p + ".qs-prev")
			continue
		}
		if err != nil {
			return err
		}
		st, _ := os.Stat(p)
		mode := os.FileMode(0o644)
		if st != nil {
			mode = st.Mode().Perm()
		}
		if err := os.WriteFile(p+".qs-prev", b, mode); err != nil {
			return err
		}
	}
	return nil
}

// RestoreFiles puts the .qs-prev copies back (a path without a backup is left alone).
func RestoreFiles(paths []string) error {
	var first error
	for _, p := range paths {
		b, err := os.ReadFile(p + ".qs-prev")
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err == nil {
			st, _ := os.Stat(p + ".qs-prev")
			mode := os.FileMode(0o644)
			if st != nil {
				mode = st.Mode().Perm()
			}
			err = os.WriteFile(p, b, mode)
		}
		if err != nil && first == nil {
			first = err
		}
	}
	return first
}

// CheckClickHouseConfig is a plausibility check of a settings file the control plane hands over (name is users.xml or memory.xml): it must be an
// XML document with the <clickhouse> root and, for users.xml, the compatibility setting the product relies on from the target line on.
func CheckClickHouseConfig(name, content string) error {
	if name != "users.xml" && name != "memory.xml" {
		return fmt.Errorf("unknown settings file %q", name)
	}
	c := strings.TrimSpace(content)
	if len(c) < 20 || len(c) > 256<<10 || !strings.Contains(c, "<clickhouse") || !strings.HasSuffix(c, "</clickhouse>") {
		return fmt.Errorf("%s is not a ClickHouse settings document", name)
	}
	if name == "users.xml" && !strings.Contains(c, "<compatibility>24.3</compatibility>") {
		return fmt.Errorf("users.xml of this release lacks <compatibility>24.3</compatibility>")
	}
	if name == "memory.xml" && !strings.Contains(c, "<async_load_databases>false</async_load_databases>") {
		return fmt.Errorf("memory.xml of this release lacks async_load_databases=false")
	}
	return nil
}
