// SPDX-License-Identifier: Apache-2.0

package brokerkit

// Read tools for v3 workers (M2.2 groundwork): any broker's MCP-style read
// tools exposed over one small HTTP surface, every call decided by the
// control plane first.
//
//	GET  /v3/tools  the tool list (name, description, input schema) and the
//	                action every call is decided for: no secrets, so no token
//	                needed; the decision is per call
//	POST /v3/call   {tool, args, operation_id?} with the execution's broker token
//
// Each call asks /b/decide for Action on resource "tool:<broker>/<tool>",
// with ResultClass: the control plane raises the conversation's class to it
// before the result is returned (what a worker reads from the cluster is
// private data: a shareable conversation that reads it becomes private and
// loses public research). Write tools are never exposed here.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

// ReadTool is one read-only tool (the MCP server's shape, without the mcp
// package dependency).
type ReadTool struct {
	Name, Description string
	InputSchema       map[string]any
	Handler           func(ctx context.Context, args json.RawMessage) (any, error)
	// Target (optional) names what a call reads, from its arguments: the
	// resource decided (e.g. repo:<id>) and the result's class, in place of
	// tool:<Broker>/<tool> and ResultClass (ADR-0020). An error refuses the
	// call before anything is decided. An empty resource means the handler's
	// own control-plane request decides (a listing filtered by the policy);
	// nothing else is read then.
	Target func(args json.RawMessage) (resource, class string, err error)
}

type tokenKey struct{}

// ExecutionToken is the calling execution's broker token, for a handler
// that asks the control plane itself.
func ExecutionToken(ctx context.Context) string {
	t, _ := ctx.Value(tokenKey{}).(string)
	return t
}

type ToolServer struct {
	Broker      string // e.g. cluster-read: resources are tool:<Broker>/<tool>
	Action      string // e.g. ops.read
	ResultClass string // e.g. internal-private
	Tools       []ReadTool
	CP          interface {
		Decide(ctx context.Context, r Request) (Decision, error)
	}
	Limiter *Limiter
	Now     func() time.Time
	// Redact, if set, runs on every result before it leaves (the broker's
	// own output redaction).
	Redact func(any) any
	// Timeout bounds one call (default 30 s).
	Timeout time.Duration
}

func (s *ToolServer) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v3/tools", func(w http.ResponseWriter, _ *http.Request) {
		type t struct {
			Name        string         `json:"name"`
			Description string         `json:"description"`
			InputSchema map[string]any `json:"input_schema"`
		}
		out := make([]t, 0, len(s.Tools))
		for _, x := range s.Tools {
			out = append(out, t{x.Name, x.Description, x.InputSchema})
		}
		WriteJSON(w, 200, map[string]any{"broker": s.Broker, "action": s.Action, "result_class": s.ResultClass, "tools": out})
	})
	mux.HandleFunc("POST /v3/call", s.call)
	return mux
}

func (s *ToolServer) call(w http.ResponseWriter, r *http.Request) {
	tok := BearerToken(r)
	if tok == "" {
		WriteJSON(w, 401, map[string]string{"error": "execution token required"})
		return
	}
	var in struct {
		Tool        string          `json:"tool"`
		Args        json.RawMessage `json:"args"`
		OperationID string          `json:"operation_id"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		WriteJSON(w, 400, map[string]string{"error": "body: {tool, args, operation_id?}"})
		return
	}
	var tool *ReadTool
	for i := range s.Tools {
		if s.Tools[i].Name == in.Tool {
			tool = &s.Tools[i]
		}
	}
	if tool == nil {
		WriteJSON(w, 404, map[string]string{"error": "no such tool"})
		return
	}
	if len(in.Args) == 0 {
		in.Args = json.RawMessage(`{}`)
	}
	if in.OperationID == "" || len(in.OperationID) > 64 {
		b := make([]byte, 8)
		_, _ = rand.Read(b)
		in.OperationID = s.Broker + "-" + hex.EncodeToString(b)
	}
	resource, class := "tool:"+s.Broker+"/"+tool.Name, s.ResultClass
	if tool.Target != nil {
		var err error
		if resource, class, err = tool.Target(in.Args); err != nil {
			WriteJSON(w, 422, map[string]string{"error": err.Error()})
			return
		}
	}
	if resource != "" {
		d, err := s.CP.Decide(r.Context(), Request{ExecutionToken: tok, OperationID: in.OperationID, Action: s.Action,
			Resource: map[string]any{"id": resource}, ResultClass: class})
		switch {
		case err != nil:
			WriteJSON(w, 503, map[string]string{"error": "authorization unavailable; nothing was read"})
			return
		case d.Outcome != "allow":
			WriteJSON(w, 403, map[string]string{"error": "this execution may not use " + tool.Name + forWhat(resource, tool.Target != nil)})
			return
		}
		now := time.Now
		if s.Now != nil {
			now = s.Now
		}
		if s.Limiter != nil && !s.Limiter.Allow(d.Execution, now()) {
			WriteJSON(w, 429, map[string]string{"error": "this execution has used its calls for the last hour"})
			return
		}
	}
	timeout := s.Timeout
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.WithValue(r.Context(), tokenKey{}, tok), timeout)
	defer cancel()
	res, err := tool.Handler(ctx, in.Args)
	if err != nil {
		msg := err.Error()
		var te interface{ ToolMessage() string }
		if errors.As(err, &te) {
			msg = te.ToolMessage()
		}
		WriteJSON(w, 422, map[string]string{"error": msg})
		return
	}
	if s.Redact != nil {
		res = s.Redact(res)
	}
	WriteJSON(w, 200, map[string]any{"result": res, "class": class})
}

// forWhat names the resource in a refusal when it came from the arguments
// (the caller chose it, so it may hear it back).
func forWhat(resource string, fromArgs bool) string {
	if !fromArgs {
		return ""
	}
	return " on " + resource
}
