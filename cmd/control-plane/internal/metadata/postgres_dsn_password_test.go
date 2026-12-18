// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package metadata

import "testing"

func TestReplacePasswordInDSNHandlesQuotedKeyValuePasswords(t *testing.T) {
	in := `host='a,b' port='5432,5432' user='u' password='old pass\'x' dbname='d' target_session_attrs=read-write`
	got, err := replacePasswordInDSN(in, `n'e w`)
	want := `host='a,b' port='5432,5432' user='u' password='n\'e w' dbname='d' target_session_attrs=read-write`
	if err != nil || got != want {
		t.Fatalf("\n got %s\nwant %s %v", got, want, err)
	}
	got, _ = replacePasswordInDSN("host=a user=u password=plain dbname=d", "x y")
	if got != "host=a user=u password='x y' dbname=d" {
		t.Fatalf("tırnaksız eski değer: %s", got)
	}
}
