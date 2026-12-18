// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package chschema holds the ClickHouse table-definition helpers that the Community restore path needs: a backup taken on a cluster
// (Replicated*MergeTree tables) is restored as plain MergeTree tables on a single server, and the cluster schema table is skipped. The
// cluster tooling itself (replication, Keeper, schema sync) is Enterprise (ee/chcluster).
package chschema

import (
	"errors"
	"regexp"
	"strings"
)

// SchemaTable is the (itself replicated) table that carries the cluster's table definitions: the first node writes every table's CREATE query and a
// joining node creates its tables from exactly that definition (same column order, engine settings and storage policy as the first node).
const SchemaTable = "qs_cluster_schema"

var replicatedEngineRE = regexp.MustCompile(`(?i)ENGINE\s*=\s*Replicated([A-Za-z]*)MergeTree\s*\(`)

var uuidRE = regexp.MustCompile(`(?i)\s+UUID\s+'[0-9a-f-]+'`)

var createHeadRE = regexp.MustCompile("(?is)^\\s*(?:CREATE|ATTACH)\\s+TABLE\\s+(?:IF\\s+NOT\\s+EXISTS\\s+)?(?:`[^`]+`|[A-Za-z_][A-Za-z0-9_]*)(?:\\.(?:`[^`]+`|[A-Za-z_][A-Za-z0-9_]*))?")

// Dereplicate turns a Replicated*MergeTree engine into the non-replicated engine of the same family (the Keeper path and replica name are
// dropped, the other arguments stay). A non-replicated definition is returned unchanged.
func Dereplicate(create string) (string, error) {
	loc := replicatedEngineRE.FindStringSubmatchIndex(create)
	if loc == nil {
		return create, nil
	}
	family := create[loc[2]:loc[3]]
	open := loc[1] - 1
	depth, end, inStr := 0, -1, false
	var args []string
	last := open + 1
	for i := open; i < len(create) && end < 0; i++ {
		c := create[i]
		switch {
		case inStr:
			if c == '\\' {
				i++
			} else if c == '\'' {
				inStr = false
			}
		case c == '\'':
			inStr = true
		case c == '(':
			depth++
		case c == ')':
			depth--
			if depth == 0 {
				args = append(args, strings.TrimSpace(create[last:i]))
				end = i
			}
		case c == ',' && depth == 1:
			args = append(args, strings.TrimSpace(create[last:i]))
			last = i + 1
		}
	}
	if end < 0 {
		return "", errors.New("Replicated motor bağımsız değişkenleri çözümlenemedi")
	}
	rest := []string{}
	if len(args) >= 2 && strings.HasPrefix(args[0], "'") {
		rest = args[2:]
	} else if len(args) == 1 && args[0] == "" {
		rest = nil
	} else {
		rest = args // Replicated with the default path (no arguments): everything is an engine argument
	}
	return create[:loc[0]] + "ENGINE = " + family + "MergeTree(" + strings.Join(rest, ", ") + ")" + create[end+1:], nil
}

// LocalCreate builds a non-replicated CREATE TABLE for the given name from a CREATE/ATTACH definition in a backup or system.tables (the UUID is
// dropped). Restore verification and DR restore create their temporary tables with it: restoring a replicated table under another name collides
// with the replica on the same Keeper path, and a server without Keeper cannot create it at all.
func LocalCreate(def, db, table string) (string, error) {
	d, err := Dereplicate(def)
	if err != nil {
		return "", err
	}
	d = uuidRE.ReplaceAllString(d, "")
	loc := createHeadRE.FindStringIndex(d)
	if loc == nil {
		return "", errors.New("tablo tanımı tanınmadı")
	}
	return "CREATE TABLE " + ident(db) + "." + ident(table) + d[loc[1]:], nil
}

func ident(s string) string { return "`" + strings.ReplaceAll(s, "`", "``") + "`" }
