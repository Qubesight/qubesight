// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package notify

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/url"
	"strconv"
	"time"
)

// WebhookConfig is a signed JSON webhook target (SIEM/ITSM/ChatOps).
type WebhookConfig struct {
	URL            string            `json:"url"`
	Secret         string            `json:"secret,omitempty"` // for the HMAC-SHA256 signature
	Headers        map[string]string `json:"headers"`
	TimeoutSeconds int               `json:"timeout_seconds"`
	CAFile         string            `json:"ca_file,omitempty"`
}

func (c *WebhookConfig) Validate() error {
	u, err := url.Parse(c.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("webhook URL'si http(s) olmalı")
	}
	if c.TimeoutSeconds <= 0 {
		c.TimeoutSeconds = 10
	}
	return nil
}

// SignWebhook produces a signature for the body in the form "t=<unix>,v1=<hex>" (the timestamp is included in the signature to prevent
// replay attacks: HMAC(secret, t + "." + body)).
func SignWebhook(secret string, ts time.Time, body []byte) string {
	t := strconv.FormatInt(ts.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(t + "."))
	mac.Write(body)
	return "t=" + t + ",v1=" + hex.EncodeToString(mac.Sum(nil))
}

// SendWebhook POSTs the JSON body. A 2xx response is success; 429/5xx returns *HTTPError (Retryable).
func SendWebhook(ctx context.Context, cfg WebhookConfig, body []byte) error {
	if err := cfg.Validate(); err != nil {
		return &PermanentError{Err: err}
	}
	headers := map[string]string{}
	for k, v := range cfg.Headers {
		headers[k] = v
	}
	if cfg.Secret != "" {
		headers["X-QubeSight-Signature"] = SignWebhook(cfg.Secret, time.Now(), body)
	}
	return postJSON(ctx, cfg.URL, body, time.Duration(cfg.TimeoutSeconds)*time.Second, headers, cfg.CAFile)
}
