// SPDX-License-Identifier: Apache-2.0

package brokerkit

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type fakeCP struct {
	outcome string
	err     error
	got     []Request
}

func (f *fakeCP) Decide(_ context.Context, r Request) (Decision, error) {
	f.got = append(f.got, r)
	return Decision{Outcome: f.outcome, Execution: 7}, f.err
}

func TestToolServer(t *testing.T) {
	ran := 0
	cp := &fakeCP{outcome: "allow"}
	s := &ToolServer{Broker: "cluster-read", Action: "ops.read", ResultClass: "internal-private", CP: cp, Limiter: NewLimiter(100),
		Tools: []ReadTool{{Name: "list_pods", Description: "pods", InputSchema: map[string]any{"type": "object"},
			Handler: func(_ context.Context, args json.RawMessage) (any, error) {
				ran++
				return map[string]any{"pods": 3, "args": string(args)}, nil
			}}}}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	call := func(tok, body string) (int, map[string]any) {
		req, _ := http.NewRequest("POST", srv.URL+"/v3/call", strings.NewReader(body))
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var m map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&m)
		return resp.StatusCode, m
	}
	resp, _ := srv.Client().Get(srv.URL + "/v3/tools")
	var list map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&list)
	// The action lets a worker leave out a broker its scope rules out.
	if tools := list["tools"].([]any); len(tools) != 1 || tools[0].(map[string]any)["name"] != "list_pods" || list["action"] != "ops.read" {
		t.Fatalf("tool list: %v", list)
	}
	if c, m := call("tok", `{"tool":"list_pods","args":{"namespace":"x"}}`); c != 200 || m["class"] != "internal-private" || ran != 1 {
		t.Fatalf("allowed call: %d %v", c, m)
	}
	r := cp.got[0]
	if r.Action != "ops.read" || r.Resource["id"] != "tool:cluster-read/list_pods" || r.ResultClass != "internal-private" || r.ExecutionToken != "tok" {
		t.Fatalf("decision asked: %+v", r)
	}
	for name, tc := range map[string]struct {
		tok, body string
		cp        *fakeCP
		want      int
	}{
		"no token":     {"", `{"tool":"list_pods"}`, &fakeCP{outcome: "allow"}, 401},
		"unknown tool": {"tok", `{"tool":"delete_pod"}`, &fakeCP{outcome: "allow"}, 404},
		"bad body":     {"tok", `{"tool":"list_pods","extra":1}`, &fakeCP{outcome: "allow"}, 400},
		"denied":       {"tok", `{"tool":"list_pods"}`, &fakeCP{outcome: "deny"}, 403},
		"cp down":      {"tok", `{"tool":"list_pods"}`, &fakeCP{err: errors.New("down")}, 503},
	} {
		s.CP = tc.cp
		before := ran
		if c, _ := call(tc.tok, tc.body); c != tc.want || ran != before {
			t.Errorf("%s: %d (want %d), handler ran %d times", name, c, tc.want, ran-before)
		}
	}
}

// ADR-0020: a tool may name what a call reads (repo:<id>) and its class.
func TestToolServerTarget(t *testing.T) {
	cp := &fakeCP{outcome: "allow"}
	var sawToken string
	read := ReadTool{Name: "read_file", InputSchema: map[string]any{"type": "object"},
		Target: func(args json.RawMessage) (string, string, error) {
			var a struct{ Repo string }
			_ = json.Unmarshal(args, &a)
			switch a.Repo {
			case "pub":
				return "repo:pub", "public", nil
			case "priv":
				return "repo:priv", "internal-private", nil
			}
			return "", "", errors.New("unknown repository")
		},
		Handler: func(ctx context.Context, _ json.RawMessage) (any, error) { return "text", nil }}
	list := ReadTool{Name: "list_repositories", InputSchema: map[string]any{"type": "object"},
		Target: func(json.RawMessage) (string, string, error) { return "", "public", nil },
		Handler: func(ctx context.Context, _ json.RawMessage) (any, error) {
			sawToken = ExecutionToken(ctx)
			return []string{"pub"}, nil
		}}
	s := &ToolServer{Broker: "repo-read", Action: "repo.read", ResultClass: "internal-private", CP: cp, Tools: []ReadTool{read, list}}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	call := func(body string) (int, map[string]any) {
		req, _ := http.NewRequest("POST", srv.URL+"/v3/call", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer tok")
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var m map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&m)
		return resp.StatusCode, m
	}
	if c, m := call(`{"tool":"read_file","args":{"repo":"pub"}}`); c != 200 || m["class"] != "public" {
		t.Fatalf("public read: %d %v", c, m)
	}
	if r := cp.got[0]; r.Resource["id"] != "repo:pub" || r.ResultClass != "public" || r.Action != "repo.read" {
		t.Fatalf("decided %+v", r)
	}
	if c, m := call(`{"tool":"read_file","args":{"repo":"priv"}}`); c != 200 || m["class"] != "internal-private" || cp.got[1].ResultClass != "internal-private" {
		t.Fatalf("private read: %d %v", c, m)
	}
	if c, _ := call(`{"tool":"read_file","args":{"repo":"nope"}}`); c != 422 || len(cp.got) != 2 {
		t.Fatalf("unknown repository: %d, %d decisions", c, len(cp.got))
	}
	cp.outcome = "deny"
	if c, m := call(`{"tool":"read_file","args":{"repo":"pub"}}`); c != 403 || !strings.Contains(m["error"].(string), "repo:pub") {
		t.Fatalf("denied: %d %v", c, m)
	}
	// The listing is decided by its own control-plane call, with the token.
	n := len(cp.got)
	if c, _ := call(`{"tool":"list_repositories"}`); c != 200 || sawToken != "tok" || len(cp.got) != n {
		t.Fatalf("listing: %d token %q, %d decisions", c, sawToken, len(cp.got)-n)
	}
}
