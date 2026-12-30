// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// Paths the gate forwards; everything else is 403. Batches, Files, Skills,
// Managed Agents and the Admin API are deliberately absent.
var allowedRoutes = map[string]string{
	"/v1/messages":              http.MethodPost,
	"/v1/messages/count_tokens": http.MethodPost,
}

// Model-discovery probes Hermes sends to every custom provider, looking for a
// model list or a local server (Ollama, llama.cpp, LM Studio), even with
// discover_models off. Answered 404 here and never forwarded, with their own
// reason so they don't set off the endpoint alert. Exact paths, GET only:
// anything else unknown is still path_not_allowed. Anthropic's own model list
// (/v1/models, /v1/models/{id}) is one too: forwarded, it returned 400 to
// Hermes several times a day (Phase 1 retro), and the role's models are fixed
// by this gate's config anyway.
var discoveryProbes = map[string]bool{
	"/v1/models": true, "/models": true, "/api/v1/models": true, "/api/tags": true, "/props": true, "/v1/props": true, "/version": true,
}

// Server-side tools that make Anthropic reach the network on the caller's
// behalf, bypassing the cluster egress policy (T2, T9). Every non-custom tool
// type is denied unless allowed_tool_types lists it; these only get a more
// specific rejection reason.
var egressToolPrefixes = []string{"web_search", "web_fetch", "code_execution", "mcp_toolset"}

// Request headers never forwarded. Credentials are replaced by the role key.
var dropRequestHeaders = map[string]bool{
	"X-Api-Key": true, "Authorization": true, "Cookie": true, "Accept-Encoding": true,
	"Connection": true, "Keep-Alive": true, "Proxy-Authorization": true, "Proxy-Connection": true,
	"Te": true, "Trailer": true, "Transfer-Encoding": true, "Upgrade": true, "Host": true,
	"Content-Length": true, "Forwarded": true, "X-Forwarded-For": true, "X-Forwarded-Host": true,
	"X-Forwarded-Proto": true, "X-Real-Ip": true,
}

var dropResponseHeaders = map[string]bool{
	"Set-Cookie": true, "Connection": true, "Keep-Alive": true, "Transfer-Encoding": true,
	"Content-Length": true, "Content-Encoding": true, "Trailer": true, "Upgrade": true,
}

type Gate struct {
	cfg     *Config
	budgets *Budgets
	metrics *Metrics
	client  *http.Client
	// cpClient reaches the control plane (roles with execution_tokens).
	cpClient *http.Client
	log      *slog.Logger
	now      func() time.Time
	// warm: what each execution's last call left in the provider's cache
	// (warm.go), so the next call's hold prices a re-read as one.
	warm warmth
}

// requestInfo is what the gate reads from a request body.
type requestInfo struct {
	Model     string `json:"model"`
	MaxTokens int64  `json:"max_tokens"`
	// KeepAlive: max_tokens is present and 0, not streamed. The provider then
	// writes nothing and only refreshes its prompt cache.
	KeepAlive  bool            `json:"-"`
	Stream     bool            `json:"stream"`
	Tools      []toolDef       `json:"tools"`
	MCPServers json.RawMessage `json:"mcp_servers"`
	Container  json.RawMessage `json:"container"`
	Fallbacks  json.RawMessage `json:"fallbacks"`
}

type toolDef struct {
	Type string `json:"type"`
	Name string `json:"name"`
}

type rejection struct {
	status int
	reason string
	msg    string
}

func (g *Gate) handler(r *Role) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		g.serve(r, w, req)
	})
}

func (g *Gate) serve(role *Role, w http.ResponseWriter, req *http.Request) {
	start := g.now()
	rec := auditRecord{Role: role.Name, Method: req.Method, Path: req.URL.Path, ID: newID()}
	defer func() {
		rec.LatencyMS = g.now().Sub(start).Milliseconds()
		g.audit(rec)
	}()

	reject := func(rj rejection) {
		rec.Status, rec.Rejected = rj.status, rj.reason
		if at := windowReset(rj.reason, start); !at.IsZero() {
			// A spend window opens again on the clock: say when, so a caller
			// can wait for it instead of failing (Retry-After, in seconds).
			w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(at.Sub(start).Seconds()))))
			// But not inside its client library: Anthropic's sleep for as long
			// as Retry-After says, so at the daily cap a run sat for hours
			// looking busy (2026-12-23). This header tells them not to retry.
			w.Header().Set("X-Should-Retry", "false")
			rj.msg += "; it resets at " + at.Format(time.RFC3339)
		}
		g.metrics.Add("model_gate_rejections_total", 1, "role", role.Name, "reason", rj.reason)
		g.metrics.Add("model_gate_requests_total", 1, "role", role.Name, "outcome", "rejected", "status", fmt.Sprintf("%dxx", rj.status/100))
		writeAPIError(w, rj.status, rj.msg)
	}

	if rj := checkRoute(req); rj != nil {
		reject(*rj)
		return
	}
	isMessages := req.URL.Path == "/v1/messages"
	if isMessages {
		if reason := g.budgets.Check(role, start); reason != "" {
			reject(rejection{http.StatusTooManyRequests, reason, "model-gate: " + strings.ReplaceAll(reason, "_", " ") + " for role " + role.Name})
			return
		}
	}

	var body []byte
	var reserved, charge float64 // reservation and what Settle will charge
	var execToken string         // token-mode roles: the worker's execution token
	var cpReserved bool          // the control plane holds a reservation to settle
	var settledFromUsage bool
	var warmKey string
	var prompt promptPrint
	if req.Method == http.MethodPost {
		var err error
		body, err = io.ReadAll(http.MaxBytesReader(w, req.Body, g.cfg.MaxRequestBytes))
		if err != nil {
			reject(rejection{http.StatusRequestEntityTooLarge, "request_too_large", "model-gate: request body too large or unreadable"})
			return
		}
		var info requestInfo
		if err := json.Unmarshal(body, &info); err != nil {
			reject(rejection{http.StatusBadRequest, "invalid_json", "model-gate: request body is not valid JSON"})
			return
		}
		if err := checkUnambiguous(body); err != nil {
			reject(rejection{http.StatusBadRequest, "ambiguous_json", "model-gate: ambiguous request body: " + err.Error()})
			return
		}
		if err := checkSources(body); err != nil {
			reject(rejection{http.StatusForbidden, "source_not_allowed", "model-gate: " + err.Error()})
			return
		}
		info.KeepAlive = info.MaxTokens == 0 && !info.Stream && explicitZeroMaxTokens(body)
		rec.Model, rec.Stream, rec.MaxTokens = info.Model, info.Stream, info.MaxTokens
		if isMessages && role.ClampMaxTokens && info.MaxTokens > role.MaxTokensPerRequest {
			clamped, err := setMaxTokens(body, role.MaxTokensPerRequest)
			if err != nil {
				reject(rejection{http.StatusBadRequest, "invalid_json", "model-gate: request body is not a JSON object"})
				return
			}
			body = clamped
			rec.MaxTokensRequested, rec.MaxTokens = info.MaxTokens, role.MaxTokensPerRequest
			info.MaxTokens = role.MaxTokensPerRequest
		}
		if rj := checkBody(role, &info, isMessages); rj != nil {
			reject(*rj)
			return
		}
		if isMessages {
			reserved = g.cfg.reservationUSD(role, &info, body)
		}
		if role.ExecutionTokens {
			execToken = executionToken(req)
			if isMessages && execToken != "" && !nonEmptyJSON(info.Fallbacks) {
				warmKey, prompt = tokenKey(execToken), fingerprint(body, g.cfg.BytesPerToken)
				reserved = min(reserved, g.cfg.warmReservationUSD(&info, body, g.warm.cached(warmKey, prompt, start)))
			}
			if role.InferenceGeo == "by_class" {
				reserved *= g.cfg.USMultiplier // where it runs is known only once it is authorized
			}
			// The same reservation is held against the assignment's budget
			// in the control plane (OD-15) and settled there below.
			if rj := g.authorize(req.Context(), execToken, rec.ID, requestModels(&info), reserved, &rec); rj != nil {
				reject(*rj)
				return
			}
			cpReserved = reserved > 0
			if isMessages && role.InferenceGeo == "by_class" {
				rec.InferenceGeo = "us"
				if rec.public {
					rec.InferenceGeo = "global"
				}
				if body, err = setField(body, "inference_geo", strconv.Quote(rec.InferenceGeo)); err != nil {
					g.settleControlPlane(rec.ID+":"+rec.Model, 0, "")
					reject(rejection{http.StatusBadRequest, "invalid_json", "model-gate: request body is not a JSON object"})
					return
				}
			}
		}
		if isMessages {
			if reason := g.budgets.Reserve(role, rec.ID, reserved, start); reason != "" {
				reject(rejection{http.StatusTooManyRequests, reason, "model-gate: " + strings.ReplaceAll(reason, "_", " ") + " for role " + role.Name})
				return
			}
			rec.ReservedUSD = reserved
			// Until something better is known, the outcome is uncertain and
			// the reservation is what gets charged (S-12).
			charge = reserved
			defer func() {
				hourUSD, dayUSD := g.budgets.Settle(role.Name, rec.ID, charge, g.now())
				if cpReserved {
					g.settleControlPlane(rec.ID+":"+rec.Model, charge, rec.Error)
				}
				rec.CostUSD, rec.HourUSD, rec.DayUSD = charge, hourUSD, dayUSD
				if charge > 0 {
					g.metrics.Add("model_gate_cost_usd_total", charge, "role", role.Name)
				}
				if charge == reserved && !settledFromUsage && reserved > 0 {
					rec.ChargedReservation = true
					g.metrics.Add("model_gate_reservation_charged_total", 1, "role", role.Name)
				}
				if settledFromUsage && warmKey != "" && rec.Error == "" && rec.CacheReadTokens+rec.CacheWriteTokens > 0 {
					g.warm.keep(warmKey, prompt, start)
				}
				if settledFromUsage && charge > reserved {
					g.metrics.Add("model_gate_reservation_exceeded_total", 1, "role", role.Name)
				}
			}()
		}
	}

	betas, rj := filterBetas(role, req.Header.Values("Anthropic-Beta"))
	if rj != nil {
		charge = 0 // refused before anything was sent: nothing to pay for
		reject(*rj)
		return
	}

	upCtx, cutUpstream := context.WithCancel(req.Context())
	defer cutUpstream()
	var revoked atomic.Bool
	var revokeReason atomic.Value
	if execToken != "" {
		// A stream outlives its authorization check: while it runs, keep
		// asking whether the execution is still live, and cut it when not
		// (review finding 7, OD-15 cancellation).
		stopWatch := g.watchExecution(upCtx, execToken, func(why string) {
			revokeReason.Store(why)
			revoked.Store(true)
			cutUpstream()
		})
		defer stopWatch()
	}
	up, err := http.NewRequestWithContext(upCtx, req.Method, g.cfg.Upstream+req.URL.Path, bytes.NewReader(body))
	if err != nil {
		charge = 0 // nothing was sent
		reject(rejection{http.StatusInternalServerError, "internal", "model-gate: internal error"})
		return
	}
	up.URL.RawQuery = req.URL.RawQuery
	for k, vs := range req.Header {
		if dropRequestHeaders[http.CanonicalHeaderKey(k)] || http.CanonicalHeaderKey(k) == "Anthropic-Beta" {
			continue
		}
		for _, v := range vs {
			up.Header.Add(k, v)
		}
	}
	for _, b := range betas {
		up.Header.Add("Anthropic-Beta", b)
	}
	up.Header.Set("X-Api-Key", role.key)
	up.ContentLength = int64(len(body))

	g.capture(role, rec.ID, "request", body)

	resp, err := g.client.Do(up)
	if err != nil {
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "dial" {
			charge = 0 // never connected, so never sent
		}
		rec.Status, rec.Error = http.StatusBadGateway, "upstream_unreachable"
		switch {
		case revoked.Load():
			// Cut before the response started: the execution was revoked.
			rec.Error = errRevoked
		case req.Context().Err() != nil:
			// The client went away (e.g. its worker was stopped) before the
			// response started; the reservation stays charged unless the dial
			// never happened.
			rec.Error = errClientGone
		}
		rec.Detail = err.Error() // transport error: URL and cause only, never headers
		g.metrics.Add("model_gate_requests_total", 1, "role", role.Name, "outcome", "upstream_error", "status", "5xx")
		writeAPIError(w, http.StatusBadGateway, "model-gate: upstream unreachable")
		return
	}
	defer resp.Body.Close()
	rec.Status = resp.StatusCode
	rec.UpstreamRequestID = resp.Header.Get("Request-Id")

	for k, vs := range resp.Header {
		if dropResponseHeaders[http.CanonicalHeaderKey(k)] {
			continue
		}
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}

	var usage Usage
	var model string
	var haveUsage, sawStart bool
	var deltaBytes int64
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		w.WriteHeader(resp.StatusCode)
		sse := &sseUsage{}
		capture := g.captureWriter(role, rec.ID)
		flusher, _ := w.(http.Flusher)
		buf := make([]byte, 32<<10)
		for {
			n, rerr := resp.Body.Read(buf)
			if n > 0 {
				_, _ = sse.Write(buf[:n])
				if capture != nil {
					_, _ = capture.Write(buf[:n])
				}
				if _, werr := w.Write(buf[:n]); werr != nil {
					rec.Error = errClientGone
					break
				}
				if flusher != nil {
					flusher.Flush()
				}
			}
			if rerr != nil {
				if !errors.Is(rerr, io.EOF) && rec.Error == "" {
					rec.Error = "upstream_stream_error"
					if revoked.Load() {
						rec.Error = errRevoked
						rec.Detail, _ = revokeReason.Load().(string)
					} else if req.Context().Err() != nil {
						// The read failed because the client went away.
						rec.Error = errClientGone
					}
				}
				break
			}
		}
		if capture != nil {
			_ = capture.Close()
		}
		usage, model, haveUsage = sse.Usage, sse.Model, sse.Seen
		sawStart, deltaBytes = sse.Started, sse.DeltaBytes
		if sse.Error != "" {
			rec.Error = "stream_error:" + sse.Error
		} else if !sse.Complete && rec.Error == "" && resp.StatusCode == http.StatusOK {
			rec.Error = "stream_incomplete"
		}
	} else {
		data, rerr := io.ReadAll(io.LimitReader(resp.Body, g.cfg.MaxResponseBytes+1))
		if rerr != nil || int64(len(data)) > g.cfg.MaxResponseBytes {
			rec.Status, rec.Error = http.StatusBadGateway, "upstream_response_too_large_or_broken"
			writeAPIError(w, http.StatusBadGateway, "model-gate: upstream response too large or broken")
			g.metrics.Add("model_gate_requests_total", 1, "role", role.Name, "outcome", "upstream_error", "status", "5xx")
			return
		}
		g.capture(role, rec.ID, "response", data)
		w.Header().Set("Content-Length", fmt.Sprint(len(data)))
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(data)
		if isMessages && resp.StatusCode == http.StatusOK {
			model, usage, haveUsage = parseJSONUsage(data)
		}
	}

	outcome := "ok"
	if resp.StatusCode >= 400 {
		outcome = "upstream_error"
	}
	g.metrics.Add("model_gate_requests_total", 1, "role", role.Name, "outcome", outcome, "status", fmt.Sprintf("%dxx", resp.StatusCode/100))

	if !isMessages {
		return
	}
	if resp.StatusCode >= 400 && !haveUsage {
		charge = 0 // failed requests aren't billed
	}
	if !haveUsage {
		return // uncertain: the deferred Settle charges the reservation
	}
	if model == "" {
		model = rec.Model
	}
	if usage.InferenceGeo == "" {
		usage.InferenceGeo = rec.InferenceGeo // a cut stream may not have said: what was asked for
	}
	cost, unpriced := g.cfg.totalCost(model, usage)
	switch {
	case rec.Error == "":
		charge, settledFromUsage = cost, true
	default:
		// A cut, cancelled, revoked or failed stream: the provider's final
		// usage never arrived, and what was relayed is not what it bills
		// (owner, 2026-12-13): keep the reservation, or the priced usage if
		// larger. The content seen is recorded for the audit only.
		charge = max(cost, reserved)
		settledFromUsage = cost >= reserved
		if sawStart {
			rec.EstimatedOutputTokens = max(usage.OutputTokens, int64(math.Ceil(float64(deltaBytes)/g.cfg.BytesPerToken)))
		}
	}
	rec.ResponseModel, rec.InferenceGeo = model, usage.InferenceGeo
	rec.InputTokens, rec.OutputTokens = usage.InputTokens, usage.OutputTokens
	rec.CacheReadTokens, rec.CacheWriteTokens = usage.CacheReadInputTokens, usage.CacheCreationInputTokens
	rec.Iterations = len(usage.Iterations)
	for kind, n := range map[string]int64{
		"input": usage.InputTokens, "output": usage.OutputTokens,
		"cache_read": usage.CacheReadInputTokens, "cache_write": usage.CacheCreationInputTokens,
	} {
		g.metrics.Add("model_gate_tokens_total", float64(n), "role", role.Name, "model", model, "kind", kind)
	}
	if unpriced {
		rec.Unpriced = true
		g.metrics.Add("model_gate_unpriced_total", 1, "role", role.Name, "model", model)
	}
}

// setMaxTokens returns body with max_tokens replaced, re-encoded from its
// top-level fields. checkUnambiguous has already ruled out duplicate and
// case-variant keys, so nothing else in the body changes meaning.
func setMaxTokens(body []byte, n int64) ([]byte, error) {
	return setField(body, "max_tokens", strconv.FormatInt(n, 10))
}

// setField returns body with one top-level field replaced by a JSON value.
func setField(body []byte, name, value string) ([]byte, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(body, &m); err != nil || m == nil {
		return nil, errors.New("not a JSON object")
	}
	m[name] = json.RawMessage(value)
	return json.Marshal(m)
}

// windowReset is when an exhausted spend window (a UTC clock hour or day)
// opens again; zero for any other refusal.
func windowReset(reason string, now time.Time) time.Time {
	u := now.UTC()
	switch reason {
	case "hourly_budget_exhausted":
		return u.Truncate(time.Hour).Add(time.Hour)
	case "daily_budget_exhausted":
		y, m, d := u.Date()
		return time.Date(y, m, d+1, 0, 0, 0, 0, time.UTC)
	}
	return time.Time{}
}

func checkRoute(req *http.Request) *rejection {
	path := req.URL.Path
	method, ok := allowedRoutes[path]
	modelID := strings.HasPrefix(path, "/v1/models/") && len(path) > len("/v1/models/") && !strings.Contains(path[len("/v1/models/"):], "/")
	switch {
	case !ok && req.Method == http.MethodGet && (discoveryProbes[path] || modelID):
		return &rejection{http.StatusNotFound, "discovery_probe", "model-gate: not found: " + path}
	case !ok:
		return &rejection{http.StatusForbidden, "path_not_allowed", "model-gate: endpoint not allowed: " + path}
	case req.Method != method:
		return &rejection{http.StatusMethodNotAllowed, "method_not_allowed", "model-gate: method not allowed"}
	}
	return nil
}

func checkBody(role *Role, info *requestInfo, isMessages bool) *rejection {
	if !contains(role.Models, info.Model) {
		return &rejection{http.StatusForbidden, "model_not_allowed", fmt.Sprintf("model-gate: model %q not allowed for role %s", info.Model, role.Name)}
	}
	if isMessages && !info.KeepAlive && (info.MaxTokens <= 0 || info.MaxTokens > role.MaxTokensPerRequest) {
		return &rejection{http.StatusBadRequest, "max_tokens_over_cap", fmt.Sprintf("model-gate: max_tokens must be 1..%d for role %s", role.MaxTokensPerRequest, role.Name)}
	}
	if role.NoTools && len(info.Tools) > 0 {
		return &rejection{http.StatusForbidden, "tools_not_allowed", fmt.Sprintf("model-gate: role %s may not declare tools", role.Name)}
	}
	for _, t := range info.Tools {
		if t.Type == "" || t.Type == "custom" || hasPrefixIn(role.AllowedToolTypes, t.Type) {
			continue
		}
		if hasPrefixIn(egressToolPrefixes, t.Type) {
			return &rejection{http.StatusForbidden, "server_tool_not_allowed", fmt.Sprintf("model-gate: server-side tool %q not allowed (it reaches the network from Anthropic's side)", t.Type)}
		}
		return &rejection{http.StatusForbidden, "tool_type_not_allowed", fmt.Sprintf("model-gate: tool type %q not allowed for role %s (only custom tools by default)", t.Type, role.Name)}
	}
	if nonEmptyJSON(info.MCPServers) {
		return &rejection{http.StatusForbidden, "mcp_servers_not_allowed", "model-gate: mcp_servers (MCP connector) not allowed"}
	}
	if nonEmptyJSON(info.Container) {
		return &rejection{http.StatusForbidden, "container_not_allowed", "model-gate: container (skills/code execution) not allowed"}
	}
	if nonEmptyJSON(info.Fallbacks) {
		var s string
		if json.Unmarshal(info.Fallbacks, &s) == nil {
			if !role.AllowDefaultFallbacks {
				return &rejection{http.StatusForbidden, "fallbacks_not_allowed", "model-gate: fallbacks \"default\" not allowed for this role"}
			}
		} else {
			var list []struct {
				Model string `json:"model"`
			}
			if json.Unmarshal(info.Fallbacks, &list) != nil {
				return &rejection{http.StatusBadRequest, "fallbacks_invalid", "model-gate: unrecognised fallbacks value"}
			}
			for _, f := range list {
				if !contains(role.Models, f.Model) {
					return &rejection{http.StatusForbidden, "fallback_model_not_allowed", fmt.Sprintf("model-gate: fallback model %q not allowed", f.Model)}
				}
			}
		}
	}
	return nil
}

// filterBetas splits comma-separated anthropic-beta values and rejects
// anything outside the role's allowlist (an empty list allows none).
func filterBetas(role *Role, values []string) ([]string, *rejection) {
	var out []string
	for _, v := range values {
		for b := range strings.SplitSeq(v, ",") {
			b = strings.TrimSpace(b)
			if b == "" {
				continue
			}
			if !contains(role.AllowedBetas, b) {
				return nil, &rejection{http.StatusForbidden, "beta_not_allowed", fmt.Sprintf("model-gate: anthropic-beta %q not allowed", b)}
			}
			out = append(out, b)
		}
	}
	return out, nil
}

type auditRecord struct {
	public             bool    // the control plane says the work holds only public data
	InferenceGeo       string  `json:"inference_geo,omitempty"`
	ID                 string  `json:"id"`
	Role               string  `json:"role"`
	Method             string  `json:"method"`
	Path               string  `json:"path"`
	Model              string  `json:"model,omitempty"`
	ResponseModel      string  `json:"response_model,omitempty"`
	Stream             bool    `json:"stream,omitempty"`
	MaxTokens          int64   `json:"max_tokens,omitempty"`
	MaxTokensRequested int64   `json:"max_tokens_requested,omitempty"`
	Status             int     `json:"status"`
	Rejected           string  `json:"rejected,omitempty"`
	Error              string  `json:"error,omitempty"`
	UpstreamRequestID  string  `json:"upstream_request_id,omitempty"`
	InputTokens        int64   `json:"input_tokens,omitempty"`
	OutputTokens       int64   `json:"output_tokens,omitempty"`
	CacheReadTokens    int64   `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens   int64   `json:"cache_write_tokens,omitempty"`
	Iterations         int     `json:"iterations,omitempty"`
	CostUSD            float64 `json:"cost_usd,omitempty"`
	ReservedUSD        float64 `json:"reserved_usd,omitempty"`
	Detail             string  `json:"detail,omitempty"`
	ChargedReservation bool    `json:"charged_reservation,omitempty"`
	HourUSD            float64 `json:"hour_usd,omitempty"`
	DayUSD             float64 `json:"day_usd,omitempty"`
	Unpriced           bool    `json:"unpriced,omitempty"`
	LatencyMS          int64   `json:"latency_ms"`
	// v3 roles: the execution the control plane identified, and its policy.
	Assignment    string `json:"assignment,omitempty"`
	Execution     int64  `json:"execution,omitempty"`
	PolicyVersion string `json:"policy_version,omitempty"`
	// EstimatedOutputTokens: on a stream without final usage, output
	// estimated from the relayed content (audit only; the charge is the
	// reservation).
	EstimatedOutputTokens int64 `json:"estimated_output_tokens,omitempty"`
}

func (g *Gate) audit(r auditRecord) {
	b, _ := json.Marshal(r)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	args := make([]any, 0, len(m)*2)
	for k, v := range m {
		args = append(args, k, v)
	}
	g.log.Info("request", args...)
}

// capture writes a body to the role's debug directory, if enabled.
func (g *Gate) capture(role *Role, id, kind string, data []byte) {
	if role.DebugCaptureDir == "" || len(data) == 0 {
		return
	}
	_ = os.WriteFile(filepath.Join(role.DebugCaptureDir, id+"."+kind+".json"), data, 0o600)
}

func (g *Gate) captureWriter(role *Role, id string) io.WriteCloser {
	if role.DebugCaptureDir == "" {
		return nil
	}
	f, err := os.OpenFile(filepath.Join(role.DebugCaptureDir, id+".response.sse"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil
	}
	return f
}

func writeAPIError(w http.ResponseWriter, status int, msg string) {
	typ := map[int]string{
		400: "invalid_request_error", 403: "permission_error", 404: "not_found_error",
		405: "invalid_request_error", 413: "request_too_large", 429: "rate_limit_error",
	}[status]
	if typ == "" {
		typ = "api_error"
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Model-Gate", "rejected")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type":  "error",
		"error": map[string]string{"type": typ, "message": msg},
	})
}

// errClientGone marks a stream the client cancelled (as opposed to an
// upstream failure, whose billing is uncertain).
const errClientGone = "client_disconnected"

// errRevoked marks a stream the gate cut because its execution ended
// (cancel, park, lease loss) or its liveness couldn't be confirmed; with no
// final usage it keeps its reservation.
const errRevoked = "execution_revoked"

func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func contains(list []string, s string) bool { return slices.Contains(list, s) }

func hasPrefixIn(prefixes []string, s string) bool {
	for _, p := range prefixes {
		if p != "" && strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

func nonEmptyJSON(raw json.RawMessage) bool {
	t := bytes.TrimSpace(raw)
	return len(t) > 0 && !bytes.Equal(t, []byte("null")) && !bytes.Equal(t, []byte("[]")) && !bytes.Equal(t, []byte("{}")) && !bytes.Equal(t, []byte(`""`))
}
