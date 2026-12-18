// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/chbackup"
	"github.com/qubesight/control-plane/internal/chmut"
	"github.com/qubesight/control-plane/internal/llm"
	"github.com/qubesight/control-plane/internal/notify"
)

// Bilingual (TR/EN) API responses.
//
// Backward compatibility: the "error" / "detail" / "message" fields stay TURKISH as before (existing clients, scripts and tests
// read them). The English counterpart is added beside them with a field with the "_en" suffix ("error_en", "detail_en", "message_en"); the UI selects these when in English
// mode (ui/src/lib/apiError.ts). If the English text is the same as the Turkish (like a raw Go error) the "_en" field is not written.
//
// If an error text wraps an internal error (e.g. "kaydedilemedi: <driver error>") the raw internal error text stays as is in both languages.

// Lf is a bilingual formatted text: both templates are formatted with the same arguments (raw details - address, number, Go error
// text - are the same in both languages).
func Lf(tr, en string, args ...any) Loc {
	return Loc{TR: fmt.Sprintf(tr, args...), EN: fmt.Sprintf(en, args...)}
}

// writeJSONErrorLoc writes a bilingual error response: {"status":"failed","error":TR,"detail":TR,"error_en":EN,"detail_en":EN}.
func writeJSONErrorLoc(w http.ResponseWriter, status int, msg Loc) {
	body := map[string]any{"status": "failed", "error": msg.TR, "detail": msg.TR}
	if msg.EN != "" && msg.EN != msg.TR {
		body["error_en"], body["detail_en"] = msg.EN, msg.EN
	}
	writeJSON(w, status, body)
}

// writeJSONErrorFrom writes the error; if the error (or an error it wraps) is bilingual, the English counterpart is added too. If it is not bilingual the
// response is the same as writeJSONError(w, status, err.Error()).
func writeJSONErrorFrom(w http.ResponseWriter, status int, err error) {
	writeJSONErrorLoc(w, status, locOfErr(err))
}

// locPrefix puts a bilingual prefix in front of an error ("kaydedilemedi: " + error). If the inner error is bilingual each language
// combines with its own text; if not, the raw error text is the same in both languages. If err is nil only the prefix is returned.
func locPrefix(tr, en string, err error) Loc {
	if err == nil {
		return Loc{TR: tr, EN: en}
	}
	inner := locOfErr(err)
	return Loc{TR: tr + inner.TR, EN: en + inner.EN}
}

// locText is the common interface for errors that carry bilingual text (this package's locErr and auth.LocErr).
type locText interface{ Loc() auth.LocText }

// locOfErr is the bilingual text of an error. If the outer layer is not bilingual but an error it wraps is, the full text is kept and only the
// Turkish part of the inner error is replaced with its English (the outer prefix stays Turkish; no information is lost).
func locOfErr(err error) Loc {
	if err == nil {
		return Loc{}
	}
	full := err.Error()
	var lt locText
	if errors.As(err, &lt) {
		t := lt.Loc()
		switch {
		case t.TR == full:
			return Loc{TR: full, EN: textEN(t.EN)}
		case t.TR != "" && t.EN != "" && strings.Contains(full, t.TR):
			return Loc{TR: full, EN: textEN(strings.Replace(full, t.TR, t.EN, 1))}
		}
	}
	// A ClickHouse statement that did not finish within its wait (internal/chmut) carries its own Turkish and English text; whatever a caller put around it stays.
	var pe *chmut.PendingError
	if errors.As(err, &pe) {
		tr, en := pe.Texts()
		if inner := pe.Error(); strings.Contains(full, inner) {
			return Loc{TR: strings.Replace(full, inner, tr, 1), EN: textEN(strings.Replace(full, inner, en, 1))}
		}
	}
	// A ClickHouse BACKUP / RESTORE that did not finish (internal/chbackup) carries its own Turkish and English text, the same way.
	var be *chbackup.Error
	if errors.As(err, &be) {
		tr, en := be.Texts()
		if inner := be.Error(); strings.Contains(full, inner) {
			return Loc{TR: strings.Replace(full, inner, tr, 1), EN: textEN(strings.Replace(full, inner, en, 1))}
		}
	}
	// The Turkish phrases of the large model adapter (internal/llm) and the notification senders (internal/notify: SMTP/syslog/webhook) are
	// translated in English; the provider's / server's own text stays as it is.
	// A raw database message does not leak to the user: "no record" is said in both languages.
	if errors.Is(err, sql.ErrNoRows) {
		return Loc{TR: strings.ReplaceAll(full, sql.ErrNoRows.Error(), "kayıt bulunamadı"), EN: textEN(strings.ReplaceAll(full, sql.ErrNoRows.Error(), "not found"))}
	}
	return Loc{TR: full, EN: textEN(full)}
}

// textEN translates the Turkish error phrases of the packages (llm, notify) into English; it is also used for errors of which only the text remains (the recorded last error).
func textEN(s string) string {
	if en, ok := locRegistered(strings.TrimSpace(s)); ok {
		return en
	}
	return notify.TextEN(llm.TextEN(valTextEN(s)))
}

// errTextEN is the English text of an error (including bilingual errors); nil -> "".
func errTextEN(err error) string {
	if err == nil {
		return ""
	}
	return locOfErr(err).EN
}

// locErr is a bilingual error: Error() returns the Turkish text (log, audit record, old clients); Unwrap returns the inner error wrapped with %w.
type locErr struct {
	tr, en string
	cause  error
}

func (e *locErr) Error() string     { return e.tr }
func (e *locErr) Unwrap() error     { return e.cause }
func (e *locErr) Loc() auth.LocText { return auth.LocText{TR: e.tr, EN: e.en} }
func (e *locErr) Text() Loc         { return Loc{TR: e.tr, EN: e.en} }

// errL produces a bilingual error with fixed text.
func errL(tr, en string) error {
	locRegister(tr, en)
	return &locErr{tr: tr, en: en}
}

// BilingualError renders an error for the command line and for status records: "TR / EN" when the error carries both texts, the plain text
// otherwise.
func BilingualError(err error) string {
	if err == nil {
		return ""
	}
	if l := locOfErr(err); l.EN != "" && l.EN != l.TR {
		return l.TR + " / " + l.EN
	}
	return err.Error()
}

// errLf produces a bilingual formatted error. The Turkish template is formatted with the fmt.Errorf rules (an error wrapped with %w is found with errors.Is/As);
// %w may also be used in the English template (it is formatted as text).
func errLf(tr, en string, args ...any) error {
	trErr := fmt.Errorf(tr, args...)
	return &locErr{tr: trErr.Error(), en: fmt.Errorf(en, args...).Error(), cause: errors.Unwrap(trErr)}
}

// errLfLang is errLf with one argument list per language, for arguments that read differently in TR and EN (dates in the house shape).
func errLfLang(tr string, trArgs []any, en string, enArgs []any) error {
	trErr := fmt.Errorf(tr, trArgs...)
	return &locErr{tr: trErr.Error(), en: fmt.Errorf(en, enArgs...).Error(), cause: errors.Unwrap(trErr)}
}

// writeErrorLoc writes only {"error": TR, "error_en": EN}: for endpoints that keep the old error body format without the "status"/"detail" fields.
func writeErrorLoc(w http.ResponseWriter, status int, msg Loc) {
	body := map[string]string{"error": msg.TR}
	if msg.EN != "" && msg.EN != msg.TR {
		body["error_en"] = msg.EN
	}
	writeJSON(w, status, body)
}
