// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package llm

import (
	"context"
	"fmt"

	"net/http"
	"net/textproto"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"time"
)

// Scope and identity details (2.0.94 lab finding 12): some accounts need extra headers -- on Anthropic a key not bound to a workspace needs
// "anthropic-workspace-id", on OpenAI multiple organizations/projects need "OpenAI-Organization" / "OpenAI-Project"; on Azure, resources with local authentication
// disabled (disableLocalAuth) want a Microsoft Entra ID token instead of an API key. Extra headers are free-form for every provider.

const (
	AzureAuthKey             = "key"
	AzureAuthEntra           = "entra"            // hizmet sorumlusu (tenant + client id + client secret)
	AzureAuthManagedIdentity = "managed_identity" // managed identity on an Azure VM (IMDS)

	azureScope            = "https://cognitiveservices.azure.com/.default"
	azureResource         = "https://cognitiveservices.azure.com/"
	defaultAuthorityHost  = "https://login.microsoftonline.com"
	defaultIMDSTokenURL   = "http://169.254.169.254/metadata/identity/oauth2/token"
	maxExtraHeaders       = 20
	maxExtraHeaderValue   = 4096
	tokenRefreshHeadroom  = 2 * time.Minute
	tokenRequestTimeout   = 20 * time.Second
	tokenResponseMaxBytes = 1 << 20
)

// forbiddenHeaders: headers managed by the client or belonging to the connection; they cannot be given as extra headers.
var forbiddenHeaders = map[string]bool{
	"Host": true, "Content-Length": true, "Content-Type": true, "Connection": true, "Keep-Alive": true, "Proxy-Authenticate": true,
	"Proxy-Authorization": true, "Proxy-Connection": true, "Te": true, "Trailer": true, "Transfer-Encoding": true, "Upgrade": true,
	"Accept-Encoding": true, "Expect": true,
}

// authHeaders: the providers' identity headers. They can be overridden by an extra header but a warning is given (if done by mistake the key is wasted).
var authHeaders = map[string]bool{"Authorization": true, "Api-Key": true, "X-Api-Key": true, "X-Goog-Api-Key": true, "Anthropic-Version": true}

var headerNameRE = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]{1,100}$")

// ValidateHeaders checks the extra headers. Warnings: those that override an identity header (allowed). Returns the canonical names.
func ValidateHeaders(h map[string]string) (map[string]string, []string, error) {
	if len(h) > maxExtraHeaders {
		return nil, nil, fmt.Errorf("%w: en çok %d ek başlık", ErrConfig, maxExtraHeaders)
	}
	out := make(map[string]string, len(h))
	var warn []string
	for k, v := range h {
		name := strings.TrimSpace(k)
		if !headerNameRE.MatchString(name) {
			return nil, nil, fmt.Errorf("%w: başlık adı geçersiz: %q", ErrConfig, name)
		}
		name = textproto.CanonicalMIMEHeaderKey(name)
		if forbiddenHeaders[name] || strings.HasPrefix(name, "Proxy-") || strings.HasPrefix(name, "Sec-") {
			return nil, nil, fmt.Errorf("%w: %s başlığı ek başlık olarak verilemez", ErrConfig, name)
		}
		if strings.ContainsAny(v, "\r\n\x00") || len(v) > maxExtraHeaderValue {
			return nil, nil, fmt.Errorf("%w: %s başlığının değeri geçersiz", ErrConfig, name)
		}
		if _, dup := out[name]; dup {
			return nil, nil, fmt.Errorf("%w: %s başlığı iki kez verildi", ErrConfig, name)
		}
		if authHeaders[name] {
			warn = append(warn, name)
		}
		out[name] = v
	}
	sort.Strings(warn)
	return out, warn, nil
}

var scopeIDRE = regexp.MustCompile(`^[A-Za-z0-9_.-]{3,128}$`)

// validateScopes is the format of the scope IDs (they are not secret; they are written into the header).
func validateScopes(c Config) error {
	for _, f := range []struct{ name, v string }{{"Workspace ID", c.WorkspaceID}, {"Organization ID", c.Organization}, {"Project ID", c.Project},
		{"Tenant ID", c.TenantID}, {"Client ID", c.ClientID}} {
		if f.v != "" && !scopeIDRE.MatchString(f.v) {
			return fmt.Errorf("%w: %s biçimi geçersiz", ErrConfig, f.name)
		}
	}
	if c.AuthorityHost != "" {
		u, err := url.Parse(c.AuthorityHost)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			return fmt.Errorf("%w: Entra adresi https:// ile başlamalı", ErrConfig)
		}
	}
	return nil
}

// applyHeaders: provider-specific scope headers and extra headers (AFTER the identity header; on Bedrock called BEFORE the signature).
func applyHeaders(req *http.Request, c Config) {
	switch c.Kind {
	case Anthropic:
		if c.WorkspaceID != "" {
			req.Header.Set("anthropic-workspace-id", c.WorkspaceID)
		}
	case OpenAI, Custom:
		if c.Organization != "" {
			req.Header.Set("OpenAI-Organization", c.Organization)
		}
		if c.Project != "" {
			req.Header.Set("OpenAI-Project", c.Project)
		}
	}
	for k, v := range c.Headers {
		req.Header.Set(k, v)
	}
}

// ---- Azure: Microsoft Entra ID belirteci ----

func orStr(v, def string) string {
	if v != "" {
		return v
	}
	return def
}

type requestHeadersKey struct{}

// WithRequestHeaders adds headers to every request made under ctx by an OpenAI-compatible adapter. Only a caller that talks to this product's own peer node uses it (who asked, for the peer's list of
// running jobs); it is never set for an external provider.
func WithRequestHeaders(ctx context.Context, h map[string]string) context.Context {
	return context.WithValue(ctx, requestHeadersKey{}, h)
}

func requestHeadersOf(ctx context.Context) map[string]string {
	h, _ := ctx.Value(requestHeadersKey{}).(map[string]string)
	return h
}
