// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"errors"
	"fmt"
)

// LocErr is a bilingual (TR/EN) error: Error() gives the Turkish text (log/audit), the UI picks TR or EN according to the user's language.
// Errors that arise during setup (settings validation, provider connection) are carried with this type so that they are understandable in the English UI too, exactly where help is most needed.
type LocErr struct{ TR, EN string }

func (e *LocErr) Error() string { return e.TR }

// lerr produces a bilingual error with fixed text.
func lerr(tr, en string) error { return &LocErr{TR: tr, EN: en} }

// lerrf formats both texts with the same arguments (raw technical details - address, Go error text - are the same in both languages).
func lerrf(tr, en string, args ...any) error {
	return &LocErr{TR: fmt.Sprintf(tr, args...), EN: fmt.Sprintf(en, args...)}
}

// lwrap puts a bilingual prefix in front of an error (if the inner error is bilingual each language is combined with its own text).
func lwrap(trPrefix, enPrefix string, err error) error {
	t := AsLocText(err)
	return &LocErr{TR: trPrefix + t.TR, EN: enPrefix + t.EN}
}

// locError is an error that can carry bilingual text (LocErr and the provider's OAuth2 error response).
type locError interface{ Loc() LocText }

// Loc is the bilingual text of the error.
func (e *LocErr) Loc() LocText { return LocText{TR: e.TR, EN: e.EN} }

// AsLocText turns the error into bilingual text (if it is not bilingual, the same text in both languages).
func AsLocText(err error) LocText {
	if err == nil {
		return LocText{}
	}
	var le locError
	if errors.As(err, &le) {
		return le.Loc()
	}
	return LocText{TR: err.Error(), EN: err.Error()}
}

// LocText is a short bilingual text (the UI selects by language).
type LocText struct {
	TR string `json:"tr"`
	EN string `json:"en"`
}

func lt(tr, en string) LocText { return LocText{TR: tr, EN: en} }
