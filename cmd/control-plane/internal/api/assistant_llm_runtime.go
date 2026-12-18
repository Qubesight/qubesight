// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"fmt"
	"github.com/qubesight/control-plane/internal/llm"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// llmProvider is a llm_providers row. secret/sessionToken are decrypted secret values: they never enter JSON.
type llmProvider struct {
	ID             int64
	Name           string
	Kind           llm.Kind
	BaseURL        string
	Model          string
	APIVersion     string
	Region         string
	AccessKeyID    string
	CACertPEM      string
	MaskLiterals   bool
	TimeoutSeconds int
	Active         bool
	LastTestAt     *time.Time
	LastTestOK     *bool
	LastTestMS     *int
	LastTestError  string
	UpdatedAt      time.Time
	UpdatedBy      string
	Options        llmOptions

	secret       string
	sessionToken string
	headers      map[string]string // extra HTTP headers (values are secret)
	clientSecret string            // Azure Entra ID client secret
}

// llmOptions are the provider's non-secret scope/identity details (llm_providers.options, migration 070).
type llmOptions struct {
	WorkspaceID   string `json:"workspace_id,omitempty"`   // Anthropic
	Organization  string `json:"organization,omitempty"`   // OpenAI
	Project       string `json:"project,omitempty"`        // OpenAI
	AzureAuth     string `json:"azure_auth,omitempty"`     // key | entra | managed_identity
	TenantID      string `json:"tenant_id,omitempty"`      // Azure Entra
	ClientID      string `json:"client_id,omitempty"`      // Azure Entra / user-assigned managed identity
	AuthorityHost string `json:"authority_host,omitempty"` // Azure egemen bulut
	// DataPolicy: the data sent to the model (open | smart | strict; data_policy.go). If empty it is derived from mask_literals.
	DataPolicy string `json:"data_policy,omitempty"`
}

// llmRuntime is this node's enabled provider cache and the last call state.
type llmRuntime struct {
	mu       sync.Mutex
	loadedAt time.Time
	active   *llmProvider
	prov     llm.Provider
	provKey  string // id + updated_at: when the configuration changes the adapter is rebuilt

	lastOKAt     time.Time
	lastErr      string
	lastErrV     error
	lastErrAt    time.Time
	coolUntil    time.Time
	lastModel    string
	lastFallback time.Time
}

// llmCooldown: after the large model gives an error, the local model is used directly for this duration (so that a timeout is not waited for on every question).
const llmCooldown = 60 * time.Second

func (s *AssistantService) forgetLLM() {
	s.llm.mu.Lock()
	s.llm.loadedAt = time.Time{}
	s.llm.mu.Unlock()
}

// llmUse is which model answered a language model call (shown in the answer).
type llmUse struct {
	Source   string `json:"source"` // external | local
	Provider string `json:"provider,omitempty"`
	Kind     string `json:"kind,omitempty"`
	Model    string `json:"model,omitempty"`
	// Fallback: the large model is enabled but could not be used; the local model answered.
	Fallback *Loc `json:"fallback,omitempty"`
	// Requested: the external provider that was active and did not answer (2.0.140, F1: the answer names who really answered above and who refused here).
	Requested *llmRequested `json:"requested,omitempty"`
	// FallbackReason: the short cause of the refusal (TR + EN class, never the vendor's text); FallbackAt: when the provider last refused.
	FallbackReason *Loc       `json:"fallback_reason,omitempty"`
	FallbackAt     *time.Time `json:"fallback_at,omitempty"`
}

// complete sends the request to the enabled large model, if none to the local model. localOnly: only the local model (prompt cache warm-up).
func (s *AssistantService) complete(ctx context.Context, req llm.Request, localOnly bool) (llm.Response, llmUse, error) {
	return s.completeWith(ctx, req, nil, localOnly)
}

// completeWith: if localReq is given it goes to the local model (when there is no large model, during cooldown, or when the large model gives an error). The prompt built for the large model
// (wide evidence budget, a 2000-character organisation instruction) does not fit Gemma's 4096-token context (2.0.99).
func (s *AssistantService) completeWith(ctx context.Context, req llm.Request, localReq *llm.Request, localOnly bool) (llm.Response, llmUse, error) {
	use := llmUse{Source: "local"}
	if !localOnly {
		act, prov := s.activeLLM(ctx)
		if act != nil {
			use.Requested = &llmRequested{Provider: act.Name, Kind: string(act.Kind), Model: act.Model}
		}
		switch {
		case act == nil:
		case !enterpriseOn():
			fb := L("büyük model Enterprise özelliğidir; yerel model kullanıldı", "the large model is an Enterprise feature; the local model answered")
			use.Fallback = &fb
		case prov == nil:
			fb := L("büyük model yapılandırması geçersiz; yerel model kullanıldı", "the large-model configuration is invalid; the local model answered")
			use.Fallback = &fb
		default:
			s.llm.mu.Lock()
			cooling := time.Now().Before(s.llm.coolUntil)
			lastV, lastAt := s.llm.lastErrV, s.llm.lastErrAt
			s.llm.mu.Unlock()
			if cooling {
				// The provider refused moments ago: the built-in model answers without asking it again; the reason is the one of that refusal.
				reason := llmFailureReason(lastV)
				fb := llmFallbackNotice(reason)
				at := lastAt.UTC()
				use.Fallback, use.FallbackReason, use.FallbackAt = &fb, &reason, &at
				break
			}
			resp, err := prov.Chat(ctx, req)
			s.llm.mu.Lock()
			if err == nil {
				s.llm.lastOKAt, s.llm.lastModel = time.Now(), resp.Model
				s.llm.mu.Unlock()
				return resp, llmUse{Source: "external", Provider: act.Name, Kind: string(act.Kind), Model: orStr(resp.Model, act.Model)}, nil
			}
			if ctx.Err() != nil { // the request was cancelled (the user gave up): not the provider's fault
				s.llm.mu.Unlock()
				return llm.Response{}, use, ctx.Err()
			}
			s.llm.lastErr, s.llm.lastErrV, s.llm.lastErrAt, s.llm.coolUntil, s.llm.lastFallback = llmSafeText(err.Error()), err, time.Now(), time.Now().Add(llmCooldown), time.Now()
			s.llm.mu.Unlock()
			reason := llmFailureReason(err)
			fb, at := llmFallbackNotice(reason), time.Now().UTC()
			use.Fallback, use.FallbackReason, use.FallbackAt = &fb, &reason, &at
		}
	}
	if localReq != nil {
		req = *localReq
	}
	resp, err := s.localInfer(ctx, func(ictx context.Context) (llm.Response, error) { return s.localLLM(ictx).Chat(ictx, req) })
	if err == nil {
		s.noteTimings(resp.Timings)
	}
	if err == nil && resp.Truncated && len(req.JSONSchema) > 0 {
		// A schema-bound answer was cut at the token limit (the JSON is half): it is tried once more, asking to write shorter and with as large an answer
		// budget as the context allows; if it is cut again a typed error returns so that the caller falls back to its own rule-based result (L2).
		req2 := shorterLocalRequest(req, resp.InputTokens, s.effectiveLocalContext(ctx))
		resp, err = s.localInfer(ctx, func(ictx context.Context) (llm.Response, error) { return s.localLLM(ictx).Chat(ictx, req2) })
		if err == nil && resp.Truncated {
			return llm.Response{}, use, errLocalTruncated
		}
	}
	if err != nil {
		if errors.Is(err, errAssistantUnavailable) { // queue/watcher/limit/rule-now: the message is ready, not a network error
			return llm.Response{}, use, err
		}
		var he *llm.HTTPError
		var ne net.Error
		var ue *url.Error
		if errors.As(err, &he) && (he.Status == http.StatusBadRequest || he.Status == http.StatusRequestEntityTooLarge) {
			return llm.Response{}, use, errLf("yerel model isteği reddetti: %v", "the local model rejected the request: %v", err)
		}
		// connCut: the server went away while the answer was being read (restart mid-answer). It is a network error like the others, not "the reply could not be decoded" (lab build 24).
		if errors.As(err, &he) || errors.As(err, &ne) || errors.As(err, &ue) || connCut(err) {
			if !errors.As(err, &he) && ctx.Err() == nil {
				s.invalidateEndpoint() // network error: in a cluster the next request tries the peer
			}
			return llm.Response{}, use, fmt.Errorf("%w: %v", errAssistantUnavailable, err)
		}
		return llm.Response{}, use, errLf("asistan yanıtı çözülemedi: %v", "the assistant reply could not be decoded: %v", err)
	}
	use.Model = s.modelLabel()
	return resp, use, nil
}

// errLocalTruncated: the local model's schema-bound answer was cut at the token limit in both attempts.
var errLocalTruncated = &locErr{tr: "yerel modelin cevabı yarım kaldı", en: "the local model's answer was cut off", cause: errAssistantUnavailable}

// shorterLocalRequest is the short-mode copy of a truncated schema-bound local request: the answer budget grows as much as the context allows (at least double, at
// most 900), and a write-short instruction is added to the last user message. contextTokens is the context of the server that answers (4096 unless this node's
// server was started with a larger one, see effectiveLocalContext); the answer budget is capped at 900 either way, so a larger context never makes this request bigger.
func shorterLocalRequest(req llm.Request, inTokens, contextTokens int) llm.Request {
	r := req
	room := contextTokens - inTokens - 200 // short instruction + safety margin
	tok := max(req.MaxTokens*2, 600)
	if room > 0 && room < tok {
		tok = room
	}
	tok = min(tok, 900)
	if tok > req.MaxTokens {
		r.MaxTokens = tok
	}
	msgs := append([]llm.Message(nil), req.Messages...)
	if n := len(msgs); n > 0 {
		msgs[n-1].Content += "\n\nBE BRIEF: every text field one short sentence, at most 2 findings and 2 next steps; no extra fields."
	}
	r.Messages = msgs
	return r
}

// localLLM, yerel llama.cpp sunucusudur (OpenAI uyumlu /v1). A request to this node's own assistant that finds the server stopped is routed by the rule in
// assistant_route_retry.go.
func (s *AssistantService) localLLM(ctx context.Context) llm.Provider {
	ep := s.endpoint(ctx)
	p := s.providerFor(ctx, ep)
	if ep.Via == "peer" {
		return peerTimed{p}
	}
	if ep.Via != "local" {
		return p
	}
	return routedLocal{Provider: p, s: s, ep: ep}
}

// providerFor is the plain provider of one endpoint (the closed-connection retry of llm.WithStaleRetry included).
func (s *AssistantService) providerFor(ctx context.Context, ep assistantEndpoint) llm.Provider {
	st := s.loadSettings(ctx)
	p, err := llm.New(llm.Config{Kind: llm.Custom, BaseURL: ep.Base + "/v1", APIKey: st.Key, Model: s.modelLabel(), HTTPClient: llm.WithStaleRetry(ep.Client)})
	if err != nil { // Custom wants only a base address; url() is never empty
		panic(err)
	}
	return p
}

// AssistantLLMStatus is the large model section of the assistant state.
type AssistantLLMStatus struct {
	Enterprise bool   `json:"enterprise"`
	Active     bool   `json:"active"` // there is an enabled provider and the licence is Enterprise
	Provider   string `json:"provider,omitempty"`
	Kind       string `json:"kind,omitempty"`
	Model      string `json:"model,omitempty"`
	// Only to the administrator: the last error (the other server's message).
	LastError    string `json:"last_error,omitempty"`
	LastErrorMsg *Loc   `json:"last_error_msg,omitempty"`
	// LastErrorVendor: what the provider itself said (error message of its reply, trimmed and sanitised). Failing: the last request was refused and no
	// request has succeeded since (the provider screen shows it as failing).
	LastErrorVendor string     `json:"last_error_vendor,omitempty"`
	Failing         bool       `json:"failing"`
	LastErrorAt     *time.Time `json:"last_error_at,omitempty"`
	LastOKAt        *time.Time `json:"last_ok_at,omitempty"`
	CoolingDown     bool       `json:"cooling_down"`
}

func (s *AssistantService) llmStatus(ctx context.Context) AssistantLLMStatus {
	out := AssistantLLMStatus{Enterprise: enterpriseOn()}
	act, _ := s.activeLLM(ctx)
	if act != nil {
		out.Provider, out.Kind, out.Model = act.Name, string(act.Kind), act.Model
		out.Active = out.Enterprise
	}
	s.llm.mu.Lock()
	defer s.llm.mu.Unlock()
	if !s.llm.lastErrAt.IsZero() {
		t := s.llm.lastErrAt.UTC()
		out.LastError, out.LastErrorAt = s.llm.lastErr, &t
		if s.llm.lastErrV != nil {
			m := llmErrorLoc(s.llm.lastErrV, llm.Kind(out.Kind))
			out.LastErrorMsg = &m
			out.LastErrorVendor = llmVendorMessage(s.llm.lastErrV)
		}
	}
	if !s.llm.lastOKAt.IsZero() {
		t := s.llm.lastOKAt.UTC()
		out.LastOKAt = &t
	}
	out.CoolingDown = time.Now().Before(s.llm.coolUntil)
	out.Failing = out.Active && !s.llm.lastErrAt.IsZero() && s.llm.lastErrAt.After(s.llm.lastOKAt)
	return out
}

// displayLoc is the display time zone ("yesterday", "this month" in questions are computed in this zone).
func (s *AssistantService) displayLoc(ctx context.Context) *time.Location {
	zone := ""
	if s.a != nil && s.a.GM != nil {
		zone, _ = s.a.GM.displayTimeZone(ctx)
	}
	if zone == "" {
		zone = defaultDisplayTimeZone
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return time.UTC
	}
	return loc
}

// llmErrorLoc converts a provider error into a readable message (2.0.94 lab: "dial tcp ... connection refused", "HTTP 400: This API key is not
// scoped to a workspace..." arrived raw). The raw detail is shown separately; here only what to do is said.
func llmErrorLoc(err error, kind llm.Kind) Loc {
	if err == nil {
		return Loc{}
	}
	msg := err.Error()
	low := strings.ToLower(msg)
	var he *llm.HTTPError
	var ne net.Error
	switch {
	case kind == llm.Anthropic && (strings.Contains(low, "not scoped to a workspace") || strings.Contains(low, "anthropic-workspace-id")):
		return L("Bu Anthropic anahtarı bir workspace'e bağlı değil: formda Workspace ID girin ya da workspace'e bağlı bir API anahtarı (sk-ant-api03…) kullanın.",
			"This Anthropic key is not scoped to a workspace: enter the Workspace ID in the form or use a workspace API key (sk-ant-api03…).")
	case strings.Contains(msg, "Entra ID belirteci alınamadı"):
		return L("Microsoft Entra ID belirteci alınamadı: tenant ID, client ID ve client secret'ı denetleyin; uygulamanın kaynakta \"Cognitive Services OpenAI User\" rolü olmalı (yönetilen kimlikte VM'nin kimliği etkin ve rol atanmış olmalı).",
			"Could not get a Microsoft Entra ID token: check the tenant ID, client ID and client secret; the app needs the \"Cognitive Services OpenAI User\" role on the resource (for managed identity, the VM identity must be on and assigned that role).")
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()):
		return L("Sağlayıcı süre sınırında yanıt vermedi: adresi denetleyin ya da zaman aşımını artırın.",
			"The provider did not answer in time: check the address or raise the timeout.")
	case strings.Contains(low, "connection refused"):
		return L("Bağlantı reddedildi: adres ve port doğru mu, sunucu çalışıyor mu, arada güvenlik duvarı var mı?",
			"Connection refused: is the address and port right, is the server running, is a firewall in the way?")
	case strings.Contains(low, "no such host"):
		return L("Sunucu adı çözülemedi (DNS): adresi denetleyin.", "The host name could not be resolved (DNS): check the address.")
	case strings.Contains(low, "x509") || strings.Contains(low, "certificate"):
		return L("TLS sertifikası doğrulanamadı: kurum içi CA ise kök sertifikayı \"Ek kök sertifika\" alanına ekleyin.",
			"The TLS certificate could not be verified: for an internal CA add its root to \"Extra root certificate\".")
	case errors.Is(err, llm.ErrEmptyAnswer):
		return L("Sağlayıcı yanıt verdi ama cevabı okunamadı (boş ya da beklenmeyen biçim): ayrıntıya bakın; sürerse başka bir model deneyin.",
			"The provider answered, but its reply could not be read (empty or in an unexpected format): see the details; if it persists, try another model.")
	case errors.As(err, &he):
		switch {
		case he.Status == 401:
			return L("Anahtar geçersiz ya da iptal edilmiş (401).", "The key is invalid or revoked (401).")
		case he.Status == 403:
			return L("Anahtarın bu model ya da işlem için yetkisi yok (403): hesap/proje erişimini ve model iznini denetleyin.",
				"The key is not allowed to use this model or operation (403): check account/project access and model permission.")
		case he.Status == 404 && kind == llm.AzureOpenAI:
			return L("Dağıtım bulunamadı (404): dağıtım adını, kaynak adresini ve API sürümünü denetleyin.",
				"Deployment not found (404): check the deployment name, resource address and API version.")
		case he.Status == 404:
			return L("Model ya da adres bulunamadı (404): model adını ve taban adresi denetleyin.",
				"Model or address not found (404): check the model name and the base URL.")
		case he.Status == 429:
			return L("Hız sınırı ya da kota aşıldı (429): biraz sonra yeniden deneyin, sağlayıcıdaki kotayı denetleyin.",
				"Rate limit or quota exceeded (429): try again later and check the quota at the provider.")
		case he.Status >= 500:
			return Lf("Sağlayıcı geçici bir hata döndü (HTTP %d): biraz sonra yeniden deneyin.", "The provider returned a temporary error (HTTP %d): try again later.", he.Status)
		default:
			return Lf("Sağlayıcı isteği reddetti (HTTP %d): ayrıntıya bakın.", "The provider rejected the request (HTTP %d): see the details.", he.Status)
		}
	}
	return L("Sağlayıcıya ulaşılamadı: ayrıntıya bakın.", "The provider could not be reached: see the details.")
}

// anthropicAdminKeyLoc: an Anthropic Admin API key (sk-ant-admin...) cannot use the Messages API.
var anthropicAdminKeyLoc = L("Bu bir Anthropic Admin API anahtarı (sk-ant-admin…): yönetim içindir, model çağıramaz. Console'da bir workspace'e bağlı API anahtarı (sk-ant-api03…) oluşturup onu girin.",
	"This is an Anthropic Admin API key (sk-ant-admin…): it is for administration and cannot call models. Create a workspace API key (sk-ant-api03…) in the Console and use that.")

func (p llmProvider) config() llm.Config {
	t := p.TimeoutSeconds
	if t <= 0 {
		t = 30
	}
	c := llm.Config{Kind: p.Kind, BaseURL: p.BaseURL, APIKey: p.secret, Model: p.Model, APIVersion: p.APIVersion, Region: p.Region,
		AccessKeyID: p.AccessKeyID, SecretAccessKey: p.secret, SessionToken: p.sessionToken, CACertPEM: p.CACertPEM,
		Timeout: time.Duration(t) * time.Second, Headers: p.headers}
	o := p.Options
	switch p.Kind {
	case llm.Anthropic:
		c.WorkspaceID = o.WorkspaceID
	case llm.OpenAI, llm.Custom:
		c.Organization, c.Project = o.Organization, o.Project
	case llm.AzureOpenAI, llm.AzureFoundry:
		c.AzureAuth, c.TenantID, c.ClientID, c.AuthorityHost = o.AzureAuth, o.TenantID, o.ClientID, o.AuthorityHost
		if o.AzureAuth == llm.AzureAuthEntra {
			c.ClientSecret = p.clientSecret
		}
		if o.AzureAuth == llm.AzureAuthEntra || o.AzureAuth == llm.AzureAuthManagedIdentity {
			c.APIKey = "" // works with a token; the old API key is not sent
		}
	}
	return c
}

// In Bedrock the single secret field carries two meanings: the AWS secret key if the access key id is filled, the Bedrock API key if empty.
func (p llmProvider) llmConfig() llm.Config {
	c := p.config()
	if p.Kind == llm.Bedrock {
		if p.AccessKeyID != "" {
			c.APIKey = ""
		} else {
			c.SecretAccessKey, c.SessionToken = "", ""
		}
	} else {
		c.SecretAccessKey, c.SessionToken, c.AccessKeyID = "", "", ""
	}
	return c
}
