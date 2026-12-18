// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"regexp"
	"strconv"
	"strings"

	"github.com/qubesight/control-plane/internal/llm"
)

// Why an external provider did not answer, as shown to people (2.0.140, lab round 8 F1): a short reason for everybody who reads an answer, the vendor's own
// words (trimmed and sanitised) for the administrator's provider screen. No secret ever leaves through these texts.

const llmVendorTextMax = 200

var (
	// Key-like tokens: vendor prefixes (sk-..., AIza..., AKIA..., xoxb-...), bearer values, long unbroken token strings and URL query strings.
	llmSecretRE = regexp.MustCompile(`(?i)(bearer\s+[A-Za-z0-9._~+/=\-]{6,}|sk-[A-Za-z0-9_\-]{6,}|AIza[0-9A-Za-z_\-]{10,}|AKIA[0-9A-Z]{8,}|xox[a-z]-[A-Za-z0-9\-]{6,}|[A-Za-z0-9_\-+/=]{32,}|\?[^\s"']+)`)
	llmSpaceRE  = regexp.MustCompile(`\s+`)
)

// llmSafeText: one line, key-like tokens replaced by an ellipsis, at most llmVendorTextMax characters.
func llmSafeText(s string) string {
	s = llmSecretRE.ReplaceAllString(s, "…")
	s = strings.TrimSpace(llmSpaceRE.ReplaceAllString(s, " "))
	if r := []rune(s); len(r) > llmVendorTextMax {
		s = string(r[:llmVendorTextMax-1]) + "…"
	}
	return s
}

// llmVendorMessage: the vendor's own explanation of a refusal (the `message` of a JSON error body, else the body), sanitised. Empty for transport errors.
func llmVendorMessage(err error) string {
	var he *llm.HTTPError
	if err == nil {
		return ""
	}
	if !errors.As(err, &he) {
		return llmSafeText(err.Error())
	}
	body := strings.TrimSpace(he.Body)
	var j struct {
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
	}
	if json.Unmarshal([]byte(body), &j) == nil {
		switch {
		case j.Message != "":
			body = j.Message
		case len(j.Error) > 0:
			var inner struct {
				Message string `json:"message"`
			}
			var str string
			if json.Unmarshal(j.Error, &inner) == nil && inner.Message != "" {
				body = inner.Message
			} else if json.Unmarshal(j.Error, &str) == nil && str != "" {
				body = str
			}
		}
	}
	msg := llmSafeText(body)
	if msg == "" {
		return llmSafeText(err.Error())
	}
	return llmSafeText("HTTP " + strconv.Itoa(he.Status) + ": " + msg)
}

// llmFailureReason: the short cause of a refusal (TR + EN), a class and never the vendor's text.
func llmFailureReason(err error) Loc {
	var he *llm.HTTPError
	var ne net.Error
	if errors.As(err, &he) {
		low := strings.ToLower(he.Body)
		switch {
		case he.Status == 429 || strings.Contains(low, "usage limit") || strings.Contains(low, "quota") || strings.Contains(low, "rate limit") ||
			strings.Contains(low, "credit") || strings.Contains(low, "billing") || strings.Contains(low, "exceeded"):
			return L("kota ya da kullanım sınırı", "quota or usage limit")
		case he.Status == 401 || he.Status == 403:
			return L("kimlik doğrulama ya da yetki", "authentication or permission")
		case he.Status == 404:
			return L("model ya da adres bulunamadı", "model or address not found")
		case he.Status >= 500:
			return Lf("sağlayıcı hatası (HTTP %d)", "provider error (HTTP %d)", he.Status)
		default:
			return Lf("istek reddedildi (HTTP %d)", "request refused (HTTP %d)", he.Status)
		}
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()):
		return L("zaman aşımı", "timeout")
	case errors.As(err, &ne):
		return L("ağ hatası", "network error")
	}
	return L("yanıt alınamadı", "no usable answer")
}

// llmFallbackNotice: the sentence an answer carries when the active external provider did not answer and the built-in model did.
func llmFallbackNotice(reason Loc) Loc {
	return Loc{
		TR: "Dış sağlayıcı yanıt vermedi (" + reason.TR + "); yerleşik model yanıtladı.",
		EN: "External provider did not answer (" + reason.EN + "); answered by the built-in model.",
	}
}

// llmRequested: the external provider that was active (and refused) when the built-in model answered.
type llmRequested struct {
	Provider string `json:"provider,omitempty"`
	Kind     string `json:"kind,omitempty"`
	Model    string `json:"model,omitempty"`
}
