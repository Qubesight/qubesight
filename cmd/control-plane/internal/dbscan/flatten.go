// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package dbscan

import (
	"fmt"
	"hash/fnv"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Schemaless engines (MongoDB, Couchbase) return documents; the columns are derived from the fields of the sample documents. Nested documents are flattened with the "a.b.c" path,
// arrays are reduced to a single field as the union of their scalar elements (at most 5).

// bigNumber is an integer value that does not fit int64: it is carried as text so that it is not converted to floating point and loses digits.
type bigNumber string

// kv is an ordered document entry.
type kv struct {
	Key string
	Val any
}

// orderedDoc is a document whose field order is preserved (BSON D).
type orderedDoc []kv

const (
	maxFlattenDepth = 4
	maxDocColumns   = 200
	maxArrayItems   = 5
)

// flatDoc is a single flattened document.
type flatDoc struct {
	vals  map[string]string
	types map[string]string
	order []string
}

func newFlatDoc() *flatDoc { return &flatDoc{vals: map[string]string{}, types: map[string]string{}} }

// maxFieldPath is the maximum length of a field path (column name); a longer one is shortened and a digest of the path is appended (column name columns are limited;
// a very long nested field path must not bring down the whole run, and two paths that collide after truncation must stay separate).
const maxFieldPath = 120

func capPath(p string) string {
	r := []rune(p)
	if len(r) <= maxFieldPath {
		return p
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(p))
	return string(r[:maxFieldPath-9]) + "~" + fmt.Sprintf("%08x", h.Sum32())
}

func (f *flatDoc) set(path, val, typ string) {
	path = capPath(path)
	if _, ok := f.vals[path]; !ok {
		if len(f.order) >= maxDocColumns {
			return
		}
		f.order = append(f.order, path)
	}
	if val != "" || f.vals[path] == "" {
		f.vals[path] = val
	}
	if typ != "" {
		f.types[path] = typ
	}
}

func joinPath(prefix, key string) string {
	if prefix == "" {
		return key
	}
	return prefix + "." + key
}

func (f *flatDoc) add(prefix string, v any, depth int) {
	switch x := v.(type) {
	case nil:
		f.set(prefix, "", "")
	case orderedDoc:
		if depth >= maxFlattenDepth {
			return
		}
		for _, e := range x {
			f.add(joinPath(prefix, e.Key), e.Val, depth+1)
		}
	case map[string]any:
		if depth >= maxFlattenDepth {
			return
		}
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			f.add(joinPath(prefix, k), x[k], depth+1)
		}
	case []any:
		var parts []string
		for i, el := range x {
			if i >= maxArrayItems {
				break
			}
			switch el.(type) {
			case orderedDoc, map[string]any:
				if i == 0 {
					f.add(prefix, el, depth+1) // document array: the fields of the first element under "path.field"
				}
			default:
				if s, _ := scalarString(el); s != "" {
					parts = append(parts, s)
				}
			}
		}
		if len(parts) > 0 {
			f.set(prefix, strings.Join(parts, ","), "array")
		}
	default:
		s, t := scalarString(v)
		f.set(prefix, s, t)
	}
}

// scalarString converts a scalar value (string, number, boolean, time, ObjectID...) to text and a type name.
func scalarString(v any) (string, string) {
	switch x := v.(type) {
	case string:
		return x, "string"
	case bool:
		return strconv.FormatBool(x), "boolean"
	case int:
		return strconv.Itoa(x), "bigint"
	case int32:
		return strconv.FormatInt(int64(x), 10), "int"
	case int64:
		return strconv.FormatInt(x, 10), "bigint"
	case uint64:
		return strconv.FormatUint(x, 10), "bigint"
	case float32:
		return formatFloat(float64(x)), "double"
	case float64:
		return formatFloat(x), "double"
	case time.Time:
		return x.UTC().Format(time.RFC3339), "timestamp"
	case bigNumber:
		return string(x), "numeric"
	case []byte:
		return "", "binary"
	case fmt.Stringer:
		return x.String(), "objectid"
	}
	return fmt.Sprint(v), "other"
}

// formatFloat writes floating point numbers with an integer value without decimals (4111111111111111 -> "4111111111111111").
func formatFloat(f float64) string {
	if f == math.Trunc(f) && math.Abs(f) < 1e18 {
		return strconv.FormatInt(int64(f), 10)
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// inferSample produces the column list and aligned rows from flattened documents.
func inferSample(docs []*flatDoc) Sample {
	var order []string
	seen := map[string]bool{}
	types := map[string]string{}
	for _, d := range docs {
		for _, k := range d.order {
			if !seen[k] {
				if len(order) >= maxDocColumns {
					continue
				}
				seen[k] = true
				order = append(order, k)
			}
			if t := d.types[k]; t != "" && types[k] == "" {
				types[k] = t
			}
		}
	}
	out := Sample{}
	for _, k := range order {
		t := types[k]
		if t == "" {
			t = "other"
		}
		out.Columns = append(out.Columns, Column{Name: k, Type: t, Nullable: true})
	}
	for _, d := range docs {
		row := make([]string, len(order))
		for i, k := range order {
			row[i] = d.vals[k]
		}
		out.Rows = append(out.Rows, row)
	}
	return out
}
