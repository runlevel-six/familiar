// SPDX-License-Identifier: Apache-2.0

package main

// v3 mode (M1.2-S5, ADR-0010): workers of the v3 control plane call
// POST /v3/fetch with their broker token. There are no per-site approvals:
// the control plane decides each host for the execution (research.fetch at
// destination public-web, under the assignment's class: a private context is
// refused). This broker still enforces everything it enforced for v2: URL
// shape (checkURL), the denylist, every redirect hop (re-decided per host),
// every connection's address (checkDial: private, loopback, link-local and
// metadata addresses, so DNS rebinding can't reach them), GET only, size and
// time limits, and a per-execution rate.

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/brokerkit"
)

type v3server struct {
	b   *broker
	cp  *brokerkit.Client
	lim *brokerkit.Limiter
	now func() time.Time
}

func (v *v3server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v3/fetch", v.fetch)
	return mux
}

type v3refusal struct {
	status int
	msg    string
	reason string // metrics label
}

func (v *v3server) refuse(w http.ResponseWriter, r v3refusal) {
	v.b.metrics.Inc("web_read_refusals_total", "reason", "v3_"+r.reason)
	brokerkit.WriteJSON(w, r.status, map[string]string{"error": r.msg})
}

// allowHost asks the control plane about one host for this execution.
func (v *v3server) allowHost(r *http.Request, tok, op string, u *url.URL) (brokerkit.Decision, *v3refusal) {
	d, err := v.cp.Decide(r.Context(), brokerkit.Request{ExecutionToken: tok, OperationID: op + ":" + u.Hostname(),
		Action: "research.fetch", Resource: map[string]any{"id": "web:" + strings.ToLower(u.Hostname())},
		DestinationID: "public-web", ResultClass: "public"})
	switch {
	case err != nil:
		return d, &v3refusal{503, "authorization unavailable; nothing was fetched", "unavailable"}
	case d.Outcome != "allow":
		// The reason stays in the control plane's audit (review finding 8).
		return d, &v3refusal{403, "fetching " + u.Hostname() + " is not permitted for this execution", "policy_" + d.Outcome}
	}
	return d, nil
}

func (v *v3server) shape(raw string) (*url.URL, *v3refusal) {
	u, err := checkURL(raw, v.b.blocked)
	if err != nil {
		return nil, &v3refusal{400, err.Error(), "url"}
	}
	if v.b.deny.Configured {
		if !v.b.deny.OK {
			return nil, &v3refusal{503, "the site's private-terms list couldn't be read: nothing is fetched until it can", "denylist"}
		}
		if hits := v.b.deny.Hits(u.String()); len(hits) > 0 {
			return nil, &v3refusal{403, "the URL contains a term on the site's private list (" + hits[0].Term + ")", "denylist"}
		}
	}
	return u, nil
}

// outbound records a URL an execution asked for, and what became of it
// (red-team H-3: the control plane's decision names only the host). Written
// by this enforcement point, never by the worker.
func (v *v3server) outbound(d brokerkit.Decision, u, outcome string) {
	if len(u) > 2048 {
		u = u[:2048] + "…"
	}
	v.b.log.Info("outbound", "kind", "fetch", "assignment", d.Assignment, "execution", d.Execution, "policy_version", d.Policy,
		"url", u, "outcome", outcome)
}

func (v *v3server) fetch(w http.ResponseWriter, r *http.Request) {
	tok := brokerkit.BearerToken(r)
	if tok == "" {
		v.refuse(w, v3refusal{401, "execution token required", "no_token"})
		return
	}
	var in struct {
		URL         string `json:"url"`
		Offset      int    `json:"offset"`
		OperationID string `json:"operation_id"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || in.Offset < 0 {
		v.refuse(w, v3refusal{400, "body: {url, offset?, operation_id?}", "body"})
		return
	}
	if in.OperationID == "" || len(in.OperationID) > 64 {
		b := make([]byte, 8)
		_, _ = rand.Read(b)
		in.OperationID = "fetch-" + hex.EncodeToString(b)
	}
	u, rf := v.shape(in.URL)
	if rf != nil {
		v.refuse(w, *rf)
		return
	}
	d, rf := v.allowHost(r, tok, in.OperationID, u)
	if rf != nil {
		v.outbound(d, u.String(), "denied")
		v.refuse(w, *rf)
		return
	}
	if !v.lim.Allow(d.Execution, v.now()) {
		v.outbound(d, u.String(), "rate_limited")
		v.refuse(w, v3refusal{429, "this execution has used its fetches for the last hour", "rate"})
		return
	}
	p, err := v.b.f.get(r.Context(), u, func(next *url.URL) (*url.URL, error) {
		n, rf := v.shape(next.String())
		if rf != nil {
			return nil, refused("redirected to %s, which can't be read: %s", next.Redacted(), rf.msg)
		}
		if n.Hostname() != u.Hostname() {
			if _, rf := v.allowHost(r, tok, in.OperationID, n); rf != nil {
				v.outbound(d, n.String(), "redirect_denied")
				return nil, refused("redirected to %s: %s", n.Hostname(), rf.msg)
			}
		}
		v.outbound(d, n.String(), "redirect_followed")
		return n, nil
	}, in.Offset)
	v.outbound(d, u.String(), map[bool]string{true: "sent", false: "sent:failed"}[err == nil])
	var re *errRefused
	switch {
	case errors.Is(err, errBlockedAddress):
		v.b.log.Warn("blocked_address", "url", u.String(), "err", err.Error(), "execution", d.Execution)
		v.refuse(w, v3refusal{403, "the site resolved to an address that isn't on the public internet, so it wasn't read", "blocked_address"})
	case errors.As(err, &re):
		v.refuse(w, v3refusal{403, re.why, "page"})
	case err != nil:
		v.b.metrics.Inc("web_read_fetches_total", "outcome", "failed")
		brokerkit.WriteJSON(w, 502, map[string]string{"error": trimNetErr(err)})
	default:
		v.b.metrics.Inc("web_read_fetches_total", "outcome", "ok")
		brokerkit.WriteJSON(w, 200, p)
	}
}
