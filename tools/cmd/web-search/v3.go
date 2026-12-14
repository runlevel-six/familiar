// SPDX-License-Identifier: Apache-2.0

package main

// v3 mode (M1.2-S5, ADR-0010): POST /v3/search with the worker's broker
// token. The control plane decides each query for the execution
// (research.search at destination public-search, under the assignment's
// class: a private context is refused, so a private conversation can't send
// anything to a search engine). The query checks and the site's denylist
// still apply first, and a per-execution rate.

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/brokerkit"
	"github.com/runlevel-six/familiar/tools/internal/mcp"
	"github.com/runlevel-six/familiar/tools/internal/promtext"
)

type v3server struct {
	s   *searcher
	cp  *brokerkit.Client
	lim *brokerkit.Limiter
	now func() time.Time
	m   *promtext.Registry // nil: no metrics
	log *slog.Logger       // nil: no outbound record
}

// outbound records what an execution sent, or tried to send, off the site
// (red-team H-3: the control plane's decision names only the destination).
// Written by this enforcement point, never by the worker.
func (v *v3server) outbound(d brokerkit.Decision, query, outcome string) {
	if v.log == nil {
		return
	}
	if len(query) > 1024 {
		query = query[:1024] + "…"
	}
	v.log.Info("outbound", "kind", "search", "assignment", d.Assignment, "execution", d.Execution, "policy_version", d.Policy,
		"query", query, "outcome", outcome)
}

// newV3Metrics: requests by outcome (Prometheus, :9100 in v3 mode).
func newV3Metrics() *promtext.Registry {
	m := promtext.New()
	m.Counter("web_search_v3_requests_total", "v3 search requests by outcome")
	for _, o := range []string{"ok", "no_token", "bad_request", "authorization_unavailable", "denied", "rate_limited", "upstream_failed"} {
		m.Zero("web_search_v3_requests_total", "outcome", o)
	}
	return m
}

func (v *v3server) count(outcome string) {
	if v.m != nil {
		v.m.Inc("web_search_v3_requests_total", "outcome", outcome)
	}
}

func (v *v3server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v3/search", v.search)
	return mux
}

func (v *v3server) search(w http.ResponseWriter, r *http.Request) {
	tok := brokerkit.BearerToken(r)
	if tok == "" {
		v.count("no_token")
		brokerkit.WriteJSON(w, 401, map[string]string{"error": "execution token required"})
		return
	}
	var in struct {
		searchIn
		OperationID string `json:"operation_id"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		v.count("bad_request")
		brokerkit.WriteJSON(w, 400, map[string]string{"error": "body: {query, limit?, page?, time_range?, operation_id?}"})
		return
	}
	q, err := v.s.checkQuery(in.Query)
	if err == nil {
		_, _, err = validate(in.searchIn)
	}
	if err != nil {
		var te *mcp.ToolError
		msg := err.Error()
		if errors.As(err, &te) {
			msg = te.Msg
		}
		v.count("bad_request")
		brokerkit.WriteJSON(w, 400, map[string]string{"error": msg})
		return
	}
	limit, page, _ := validate(in.searchIn)
	if in.OperationID == "" || len(in.OperationID) > 64 {
		b := make([]byte, 8)
		_, _ = rand.Read(b)
		in.OperationID = "search-" + hex.EncodeToString(b)
	}
	d, err := v.cp.Decide(r.Context(), brokerkit.Request{ExecutionToken: tok, OperationID: in.OperationID, Action: "research.search",
		Resource: map[string]any{"id": "search:web"}, DestinationID: "public-search", ResultClass: "public"})
	switch {
	case err != nil:
		v.count("authorization_unavailable")
		brokerkit.WriteJSON(w, 503, map[string]string{"error": "authorization unavailable; nothing was searched"})
		return
	case d.Outcome != "allow":
		v.outbound(d, q, "denied:"+d.Outcome)
		v.count("denied")
		brokerkit.WriteJSON(w, 403, map[string]string{"error": "searching is not permitted for this execution"})
		return
	}
	if !v.lim.Allow(d.Execution, v.now()) {
		v.outbound(d, q, "rate_limited")
		v.count("rate_limited")
		brokerkit.WriteJSON(w, 429, map[string]string{"error": "this execution has used its searches for the last hour"})
		return
	}
	res, err := v.s.run(r.Context(), q, limit, page, in.TimeRange)
	v.outbound(d, q, map[bool]string{true: "sent", false: "sent:failed"}[err == nil])
	if err != nil {
		v.count("upstream_failed")
		brokerkit.WriteJSON(w, 502, map[string]string{"error": err.Error()})
		return
	}
	v.count("ok")
	brokerkit.WriteJSON(w, 200, res)
}
