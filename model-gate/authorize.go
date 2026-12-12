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
	DecideURL     string `json:"decide_url"`
	BrokerKeyFile string `json:"broker_key_file"`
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
	return nil
}

type decision struct {
	Outcome    string `json:"outcome"`
	Reason     string `json:"reason"`
	Assignment string `json:"assignment"`
	Execution  int64  `json:"execution"`
	Policy     string `json:"policy_version"`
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
func (g *Gate) authorize(ctx context.Context, token, opID string, models []string, rec *auditRecord) *rejection {
	cp := g.cfg.ControlPlane
	if token == "" {
		return &rejection{http.StatusUnauthorized, "execution_token_required", "model-gate: execution token required"}
	}
	for _, m := range models {
		body, _ := json.Marshal(map[string]any{
			"execution_token": token, "operation_id": opID + ":" + m, "action": "model.invoke",
			"resource": map[string]any{"id": "model:" + m}, "destination_id": cp.Destination,
		})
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
