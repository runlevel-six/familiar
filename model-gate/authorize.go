// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// ControlPlane is the v3 control plane's broker decision API. A role with
// execution_tokens set authenticates each request with the worker's
// execution token and asks the control plane whether that execution may
// send this request's context to each model it names, at this gate's
// destination. The policy's destination and data-class rules (S-16) then
// live in one place; the gate adds no rule of its own and fails closed when
// the control plane can't answer. The gate never sees signing keys: the
// control plane verifies the token.
type ControlPlane struct {
	DecideURL string `json:"decide_url"`
	// LiveCheckSeconds: how often a running stream re-checks that its
	// execution is still live (default 15).
	LiveCheckSeconds int    `json:"live_check_seconds"`
	BrokerKeyFile    string `json:"broker_key_file"`
	// Destination is the policy destination this gate's upstream is
	// (e.g. "frontier-api"). Trusted configuration, never from a request.
	Destination string `json:"destination"`
	TimeoutMS   int    `json:"timeout_ms"`

	key string
}

func (cp *ControlPlane) validate() error {
	switch {
	case cp == nil:
		return fmt.Errorf("control_plane required by roles with execution_tokens")
	case !strings.HasPrefix(cp.DecideURL, "https://") && !strings.HasPrefix(cp.DecideURL, "http://"):
		return fmt.Errorf("control_plane.decide_url must be an http(s) URL")
	case cp.BrokerKeyFile == "":
		return fmt.Errorf("control_plane.broker_key_file required")
	case cp.Destination == "":
		return fmt.Errorf("control_plane.destination required")
	}
	if cp.TimeoutMS == 0 {
		cp.TimeoutMS = 3000
	}
	if cp.LiveCheckSeconds == 0 {
		cp.LiveCheckSeconds = 15
	}
	return nil
}

type decision struct {
	Outcome    string `json:"outcome"`
	Reason     string `json:"reason"`
	Assignment string `json:"assignment"`
	Execution  int64  `json:"execution"`
	Policy     string `json:"policy_version"`
	// Public: the work holds only public data (absent from an older control
	// plane, which reads as not public).
	Public bool `json:"public"`
}

// executionToken reads the worker's token from x-api-key (what Anthropic
// clients send) or a bearer Authorization header.
func executionToken(req *http.Request) string {
	if t := strings.TrimSpace(req.Header.Get("X-Api-Key")); t != "" {
		return t
	}
	t, _ := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
	return strings.TrimSpace(t)
}

// requestModels lists the primary model and any explicit fallbacks, without
// duplicates: each is a model the context could be sent to.
func requestModels(info *requestInfo) []string {
	out := []string{info.Model}
	var list []struct {
		Model string `json:"model"`
	}
	if nonEmptyJSON(info.Fallbacks) && json.Unmarshal(info.Fallbacks, &list) == nil {
		for _, f := range list {
			if !contains(out, f.Model) {
				out = append(out, f.Model)
			}
		}
	}
	return out
}

// authorize asks the control plane about every model. Anything but allow,
// or any failure to get an answer, rejects the request.
func (g *Gate) authorize(ctx context.Context, token, opID string, models []string, reserveUSD float64, rec *auditRecord) *rejection {
	cp := g.cfg.ControlPlane
	if token == "" {
		return &rejection{http.StatusUnauthorized, "execution_token_required", "model-gate: execution token required"}
	}
	rec.public = len(models) > 0
	for i, m := range models {
		ask := map[string]any{
			"execution_token": token, "operation_id": opID + ":" + m, "action": "model.invoke",
			"resource": map[string]any{"id": "model:" + m}, "destination_id": cp.Destination,
		}
		if i == 0 && reserveUSD > 0 {
			ask["reserve_usd"] = reserveUSD // held once, with the primary model's decision
		}
		body, _ := json.Marshal(ask)
		cctx, cancel := context.WithTimeout(ctx, time.Duration(cp.TimeoutMS)*time.Millisecond)
		req, err := http.NewRequestWithContext(cctx, http.MethodPost, cp.DecideURL, bytes.NewReader(body))
		if err != nil {
			cancel()
			return &rejection{http.StatusServiceUnavailable, "control_plane_unavailable", "model-gate: authorization unavailable"}
		}
		req.Header.Set("Authorization", "Bearer "+cp.key)
		req.Header.Set("Content-Type", "application/json")
		resp, err := g.cpClient.Do(req)
		if err != nil {
			cancel()
			rec.Detail = "control plane: " + err.Error()
			return &rejection{http.StatusServiceUnavailable, "control_plane_unavailable", "model-gate: authorization unavailable"}
		}
		var d decision
		derr := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&d)
		resp.Body.Close()
		cancel()
		if resp.StatusCode != http.StatusOK || derr != nil {
			rec.Detail = fmt.Sprintf("control plane status %d", resp.StatusCode)
			return &rejection{http.StatusServiceUnavailable, "control_plane_unavailable", "model-gate: authorization unavailable"}
		}
		rec.Assignment, rec.Execution, rec.PolicyVersion = d.Assignment, d.Execution, d.Policy
		rec.public = rec.public && d.Public
		switch d.Outcome {
		case "allow":
			continue
		case "defer":
			rec.Detail = "policy: " + d.Reason
			return &rejection{http.StatusServiceUnavailable, "policy_defer", "model-gate: deferred by policy, try later"}
		case "require_approval":
			// The control plane has parked the execution for the owner.
			rec.Detail = "policy: " + d.Reason
			return &rejection{http.StatusForbidden, "policy_require_approval", "model-gate: owner approval required"}
		default:
			// The reason stays in the audit: an injected agent shouldn't get
			// to probe the policy through error messages.
			rec.Detail = "policy: " + d.Reason
			return &rejection{http.StatusForbidden, "policy_deny", fmt.Sprintf("model-gate: model %q not permitted for this execution", m)}
		}
	}
	return nil
}

// cpPost calls the control plane's broker API with the gate's broker key.
func (g *Gate) cpPost(ctx context.Context, path string, body any, out any) error {
	cp := g.cfg.ControlPlane
	b, _ := json.Marshal(body)
	cctx, cancel := context.WithTimeout(ctx, time.Duration(cp.TimeoutMS)*time.Millisecond)
	defer cancel()
	base := strings.TrimSuffix(cp.DecideURL, "/b/decide")
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, base+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+cp.key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := g.cpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("control plane %s: status %d", path, resp.StatusCode)
	}
	if out != nil {
		return json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(out)
	}
	return nil
}

// settleControlPlane reports what a reserved request cost. If it can't be
// reported the reservation stays charged there (conservative); the gate's
// audit line records the failure.
func (g *Gate) settleControlPlane(opID string, usd float64, detail string) {
	err := g.cpPost(context.Background(), "/b/settle", map[string]any{"operation_id": opID, "charged_usd": usd, "detail": detail}, nil)
	if err != nil {
		g.log.Warn("control plane settle failed; its reservation stays charged", "op", opID, "err", err)
		g.metrics.Add("model_gate_control_plane_settle_failures_total", 1)
	}
}

// watchExecution polls the control plane while a request runs and calls
// revoke once the execution is no longer live, or once liveness can't be
// confirmed (unreachable, error, timeout): fail closed (owner, 2026-12-13).
// Revocation therefore takes effect within live_check_seconds plus the
// control plane timeout. Returns a stop function.
func (g *Gate) watchExecution(ctx context.Context, token string, revoke func(why string)) func() {
	every := time.Duration(g.cfg.ControlPlane.LiveCheckSeconds) * time.Second
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				var out struct {
					Live bool `json:"live"`
				}
				err := g.cpPost(ctx, "/b/live", map[string]string{"execution_token": token}, &out)
				switch {
				case ctx.Err() != nil:
					return // the request ended on its own
				case err != nil:
					revoke("liveness check failed: " + err.Error())
					return
				case !out.Live:
					revoke("execution no longer live")
					return
				}
			}
		}
	}()
	return cancel
}
