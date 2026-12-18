// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

// nilCollections returns the paths of the nil slice/map fields in a response value. In Go a nil slice is written to JSON as null;
// the UI crashes when it takes them for arrays and calls .map/.length (e.g. no conflict in the separation of duties report -> conflicts: null).
// Nullable fields are pointers and are deliberately not walked here.
func nilCollections(v any) []string {
	var out []string
	var walk func(rv reflect.Value, path string, depth int)
	walk = func(rv reflect.Value, path string, depth int) {
		if depth > 8 {
			return
		}
		switch rv.Kind() {
		case reflect.Pointer, reflect.Interface:
			if !rv.IsNil() {
				walk(rv.Elem(), path, depth+1)
			}
		case reflect.Struct:
			if rv.Type() == reflect.TypeOf(time.Time{}) {
				return
			}
			for i := 0; i < rv.NumField(); i++ {
				f := rv.Type().Field(i)
				if !f.IsExported() || f.Tag.Get("json") == "-" {
					continue
				}
				tag := strings.Split(f.Tag.Get("json"), ",")
				name := tag[0]
				if name == "" {
					name = f.Name
				}
				// omitempty: an empty value does not appear in the JSON at all (an optional field in the UI), it does not produce null.
				if (f.Type.Kind() == reflect.Slice || f.Type.Kind() == reflect.Map) && rv.Field(i).IsNil() && len(tag) > 1 && tag[1] == "omitempty" {
					continue
				}
				walk(rv.Field(i), path+"."+name, depth+1)
			}
		case reflect.Slice:
			if rv.IsNil() {
				out = append(out, path)
				return
			}
			for i := 0; i < rv.Len() && i < 3; i++ {
				walk(rv.Index(i), fmt.Sprintf("%s[]", path), depth+1)
			}
		case reflect.Map:
			if rv.IsNil() {
				out = append(out, path)
				return
			}
			iter := rv.MapRange()
			n := 0
			for iter.Next() && n < 3 {
				walk(iter.Value(), fmt.Sprintf("%s{}", path), depth+1)
				n++
			}
		}
	}
	walk(reflect.ValueOf(v), "", 0)
	sort.Strings(out)
	return out
}

// englishLeaks walks all the English fields in a response value (Loc.EN and fields named *EN) and returns the paths of those that still contain a Turkish letter or
// unit ("1 dk önce", "evet / yes"): a translation leak appears as Turkish text in the English UI.
func englishLeaks(v any) []string {
	var out []string
	var walk func(rv reflect.Value, path string, depth int)
	walk = func(rv reflect.Value, path string, depth int) {
		if depth > 9 {
			return
		}
		switch rv.Kind() {
		case reflect.Pointer, reflect.Interface:
			if !rv.IsNil() {
				walk(rv.Elem(), path, depth+1)
			}
		case reflect.Struct:
			if rv.Type() == reflect.TypeOf(time.Time{}) {
				return
			}
			for i := 0; i < rv.NumField(); i++ {
				f := rv.Type().Field(i)
				if !f.IsExported() || f.Tag.Get("json") == "-" {
					continue
				}
				fv := rv.Field(i)
				if f.Type.Kind() == reflect.String && (f.Name == "EN" || strings.HasSuffix(f.Name, "EN")) && turkishLeak(fv.String()) {
					out = append(out, fmt.Sprintf("%s.%s = %q", path, f.Name, fv.String()))
					continue
				}
				walk(fv, path+"."+f.Name, depth+1)
			}
		case reflect.Slice, reflect.Array:
			for i := 0; i < rv.Len() && i < 40; i++ {
				walk(rv.Index(i), fmt.Sprintf("%s[%d]", path, i), depth+1)
			}
		case reflect.Map:
			iter := rv.MapRange()
			n := 0
			for iter.Next() && n < 40 {
				walk(iter.Value(), fmt.Sprintf("%s{%v}", path, iter.Key()), depth+1)
				n++
			}
		}
	}
	walk(reflect.ValueOf(v), "", 0)
	sort.Strings(out)
	return out
}

func TestEnglishLeaksHelper(t *testing.T) {
	type payload struct {
		Title Loc
		Facts []ScoreFact
		Note  string
	}
	clean := payload{Title: L("Başlık", "Title"), Facts: []ScoreFact{factL("Yedek", "Backup", "1 dk önce", "1 min ago")}, Note: "Türkçe not serbest"}
	if got := englishLeaks(clean); len(got) != 0 {
		t.Fatalf("temiz yük işaretlenmemeli: %v", got)
	}
	dirty := payload{Title: L("Başlık", "Son 3 dk önce"), Facts: []ScoreFact{factL("Yedek", "Backup", "1 dk önce", "1 dk önce"), factL("Dayanıklılık", "Tolerance", "kısmi", "partial")}}
	got := englishLeaks(&dirty)
	if len(got) != 2 || !strings.Contains(got[0], ".Facts[0].ValueEN") || !strings.Contains(got[1], ".Title.EN") {
		t.Fatalf("sızıntı yolları: %v", got)
	}
}

func TestNilCollectionsHelper(t *testing.T) {
	type inner struct {
		Items []string       `json:"items"`
		Opt   *[]string      `json:"opt"`
		M     map[string]int `json:"m"`
		Skip  []string       `json:"skip,omitempty"`
	}
	got := nilCollections(struct {
		A []int `json:"a"`
		B inner `json:"b"`
		C any   `json:"c"`
		D []inner
	}{D: []inner{{Items: []string{}, M: map[string]int{}}}})
	want := []string{".a", ".b.items", ".b.m"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("nilCollections = %v, beklenen %v", got, want)
	}
}
