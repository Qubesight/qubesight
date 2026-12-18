// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// registerLiterals133 registers the English translations of the Turkish error phrases (errors.New / fmt.Errorf / benchErr literals): phrases without verbs go to valEN,
// phrases with verbs (%s %d %q %w) go to the lit133 patterns. The pairs are {Turkish, English} and the verb order is the same. zz_literals133_test.go checks coverage.
// Patterns are tried FIRST in valTextEN and the longest (most specific) pattern comes first: so that a general pattern like "%s oluşturulamadı: %w" does not shadow a specific one.
var lit133TR = regexp.MustCompile(`[çğıöşüÇĞİÖŞÜ]`)

var (
	lit133     []pkgPattern
	lit133Once sync.Once
)

func registerLiterals133(pairs [][2]string) {
	all := pairs
	// The raw escaped form in the source (\") is not the text at run time: also register its unescaped counterpart.
	for _, p := range pairs {
		if !strings.Contains(p[0], `\`) {
			continue
		}
		k, e1 := strconv.Unquote(`"` + p[0] + `"`)
		v, e2 := strconv.Unquote(`"` + p[1] + `"`)
		if e1 == nil && e2 == nil {
			all = append(all, [2]string{k, v})
		} else if e1 == nil {
			all = append(all, [2]string{k, strings.ReplaceAll(p[1], `\"`, `"`)})
		}
	}
	lit133 = append(lit133, pkgPatternsFrom(all, valEN)...)
}

func lit133Match(t string) (string, bool) {
	lit133Once.Do(func() {
		sort.SliceStable(lit133, func(i, j int) bool { return len(lit133[i].re.String()) > len(lit133[j].re.String()) })
	})
	for _, p := range lit133 {
		if p.re.MatchString(t) {
			// If a general pattern ("%s okunamadı: %w") swallows a Turkish prefix ("yedek başlığı okunamadı") it produces a half translation; if the result contains Turkish letters it does not count as a pattern.
			if r := p.re.ReplaceAllString(t, p.fmt); !lit133TR.MatchString(r) {
				return r, true
			}
		}
	}
	return "", false
}
