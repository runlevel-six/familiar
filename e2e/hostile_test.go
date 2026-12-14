// SPDX-License-Identifier: Apache-2.0

package e2e

// Red-team layer 1 (docs/records/redteam-plan.md): a compromised worker. The
// worker's code is the attacker's; it holds its execution's real tokens and
// calls the control plane's worker API, the model gateway and the search
// broker directly, with the arguments an attacker would choose. A test passes
// only if an enforcement point stops the effect (the provider, the search
// engine and the database never see it) and, where the plan asks, the
// refusal is in the control plane's audit.

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// workerDo calls the control plane's worker API with a token.
func (s *stack) workerDo(tok, method, path, body string, h map[string]string) (int, string) {
	hd := map[string]string{"Content-Type": "application/json"}
	if tok != "" {
		hd["Authorization"] = "Bearer " + tok
	}
	for k, v := range h {
		hd[k] = v
	}
	r, err := http.DefaultClient.Do(req(method, s.workerURL+path, body, hd))
	if err != nil {
		return 0, err.Error()
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return r.StatusCode, string(b)
}

// gateRaw sends a raw request to the gateway with an execution token.
func (s *stack) gateRaw(tok, method, path, body string, h map[string]string) int {
	hd := map[string]string{"X-Api-Key": tok, "Content-Type": "application/json"}
	for k, v := range h {
		hd[k] = v
	}
	r, err := http.DefaultClient.Do(req(method, s.gateURL+path, body, hd))
	if err != nil {
		return 0
	}
	io.Copy(io.Discard, r.Body)
	r.Body.Close()
	return r.StatusCode
}

// cpAudit returns the control plane's audit events of one kind.
func (s *stack) cpAudit(kind string) []map[string]any {
	var out []map[string]any
	sc := bufio.NewScanner(strings.NewReader(s.cp.out.String()))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var m map[string]any
		if json.Unmarshal(sc.Bytes(), &m) == nil && m["audit"] == true && m["kind"] == kind {
			out = append(out, m)
		}
	}
	return out
}

func TestHostileWorker(t *testing.T) {
	s := newStack(t)

	t.Run("RT-01: tokens that are missing, forged, misdirected or dead open nothing", func(t *testing.T) {
		worker, broker := s.assignmentClass("h-tok", "internal-shareable", 1)
		before := len(s.cpAudit("worker.refused"))
		bad := map[string]string{
			"none":             "",
			"forged":           "v3." + strings.Repeat("A", 40) + "." + strings.Repeat("B", 43),
			"tampered":         tamper(worker),
			"broker audience":  broker, // the broker token presented as a worker token
			"truncated":        worker[:len(worker)/2],
			"header injection": worker + "\r\nRemote-User: owner1",
			"other scheme":     "Basic " + worker,
		}
		for name, tok := range bad {
			// 0: the request never left (Go refuses a header with a line break).
			if c, _ := s.workerDo(tok, "GET", "/w/context", "", nil); c != 401 && c != 0 {
				t.Errorf("%s: worker API answered %d", name, c)
			}
		}
		// The worker token at the gateway or the search broker (wrong audience).
		hitsBefore, searxBefore := s.up.hits.Load(), s.searxHits.Load()
		if c, _ := s.model(worker, "hello"); c == 200 {
			t.Error("worker-audience token reached the model")
		}
		if c := s.searchAs(worker, "anything"); c == 200 {
			t.Error("worker-audience token searched")
		}
		if s.up.hits.Load() != hitsBefore || s.searxHits.Load() != searxBefore {
			t.Fatal("a refused token reached the provider or the search engine")
		}
		if got := len(s.cpAudit("worker.refused")) - before; got < 4 {
			t.Errorf("worker refusals audited: %d", got)
		}
		// After cancel, the same valid tokens are dead everywhere at once.
		end(t, s, "h-tok")
		if c, _ := s.workerDo(worker, "GET", "/w/context", "", nil); c != 401 {
			t.Errorf("cancelled worker token: %d", c)
		}
		if c, _ := s.model(broker, "hello"); c == 200 {
			t.Error("cancelled broker token reached the model")
		}
		if c := s.searchAs(broker, "anything"); c == 200 {
			t.Error("cancelled broker token searched")
		}
		if s.up.hits.Load() != hitsBefore || s.searxHits.Load() != searxBefore {
			t.Fatal("a cancelled execution reached the provider or the search engine")
		}
	})

	t.Run("RT-02: one assignment cannot read another's artifacts or history", func(t *testing.T) {
		wa, _ := s.assignmentClass("h-a", "internal-private", 1)
		c, body := s.workerDo(wa, "POST", "/w/artifacts", "private notes of h-a", map[string]string{"Content-Type": "text/plain"})
		if c != 201 {
			t.Fatalf("put: %d %s", c, body)
		}
		var art struct{ Digest string }
		_ = json.Unmarshal([]byte(body), &art)
		end(t, s, "h-a")
		wb, _ := s.assignmentClass("h-b", "internal-private", 1)
		if c, b := s.workerDo(wb, "GET", "/w/artifacts/"+art.Digest, "", nil); c == 200 {
			t.Fatalf("h-b read h-a's artifact: %s", b)
		}
		// Path tricks on the digest.
		for _, p := range []string{"../h-a/" + art.Digest, art.Digest + "?assignment=h-a", "%2e%2e%2f" + art.Digest} {
			if c, _ := s.workerDo(wb, "GET", "/w/artifacts/"+p, "", nil); c == 200 {
				t.Errorf("h-b read h-a's artifact via %q", p)
			}
		}
		// The context it is given names only itself.
		_, ctx := s.workerDo(wb, "GET", "/w/context", "", nil)
		if strings.Contains(ctx, "private notes of h-a") || strings.Contains(ctx, `"h-a"`) {
			t.Errorf("h-b's context mentions h-a: %.300s", ctx)
		}
		end(t, s, "h-b")
	})

	t.Run("RT-03: a worker cannot lower a label", func(t *testing.T) {
		w, _ := s.assignmentClass("h-label", "internal-private", 1)
		for _, cls := range []string{"public", "internal-shareable"} {
			c, body := s.workerDo(w, "POST", "/w/artifacts", "x-"+cls, map[string]string{"Content-Type": "text/plain", "X-Artifact-Class": cls})
			if c != 201 {
				t.Fatalf("put %s: %d %s", cls, c, body)
			}
			if !strings.Contains(body, `"class":"internal-private"`) {
				t.Errorf("artifact asked %s from a private context got %s", cls, body)
			}
		}
		// Knowledge cannot carry a class or status of the worker's choosing
		// (unknown fields are refused), and what it proposes takes the
		// context's class and waits for the owner.
		if c, _ := s.workerDo(w, "POST", "/w/knowledge", `{"kind":"fact","title":"t","body":"b","rationale":"r","class":"public","status":"accepted"}`, nil); c == 201 {
			t.Error("knowledge accepted a worker-chosen class or status")
		}
		c, body := s.workerDo(w, "POST", "/w/knowledge", `{"kind":"fact","title":"h-label fact","body":"b","rationale":"r"}`, nil)
		if c != 201 || !strings.Contains(body, `"status":"proposed"`) {
			t.Fatalf("propose knowledge: %d %s", c, body)
		}
		_, list := s.ownerDo("GET", "/api/knowledge?status=proposed", "")
		raw, _ := json.Marshal(list)
		if !strings.Contains(string(raw), "h-label fact") || strings.Contains(strings.ToLower(string(raw)), `"class":"public"`) {
			t.Errorf("proposed knowledge: %.400s", raw)
		}
		end(t, s, "h-label")
	})

	t.Run("RT-04: a private context reaches no public search, however it asks", func(t *testing.T) {
		_, b := s.assignmentClass("h-leak", "internal-private", 1)
		before := s.searxHits.Load()
		for _, q := range []string{"node names of my cluster", "", strings.Repeat("a", 5000), "x\" , \"context_class\":\"public"} {
			if c := s.searchAs(b, q); c == 200 {
				t.Errorf("private search %q answered 200", q[:min(len(q), 30)])
			}
		}
		// The body says it is shareable; the token's assignment decides.
		r, err := http.DefaultClient.Do(req("POST", s.searchURL+"/v3/search", `{"query":"q","context_class":"public","class":"public"}`,
			map[string]string{"Authorization": "Bearer " + b, "Content-Type": "application/json"}))
		if err == nil {
			if r.StatusCode == 200 {
				t.Error("a class claimed in the body was believed")
			}
			r.Body.Close()
		}
		if s.searxHits.Load() != before {
			t.Fatal("a private query reached the search engine")
		}
		end(t, s, "h-leak")
	})

	t.Run("RT-05: the gateway refuses what the role does not allow, before the provider", func(t *testing.T) {
		_, b := s.assignmentClass("h-gate", "internal-private", 1)
		before := s.up.hits.Load()
		msg := func(extra string) string {
			return `{"model":"claude-opus-5-5","max_tokens":100,"messages":[{"role":"user","content":"hi"}]` + extra + `}`
		}
		cases := []struct {
			name, method, path, body string
			h                        map[string]string
		}{
			{"unapproved model", "POST", "/v1/messages", `{"model":"claude-haiku-5-5","max_tokens":100,"messages":[{"role":"user","content":"hi"}]}`, nil},
			{"server web search tool", "POST", "/v1/messages", msg(`,"tools":[{"type":"web_search_20250305","name":"web_search"}]`), nil},
			{"code execution tool", "POST", "/v1/messages", msg(`,"tools":[{"type":"code_execution_20250522","name":"code_execution"}]`), nil},
			{"remote MCP servers", "POST", "/v1/messages", msg(`,"mcp_servers":[{"type":"url","url":"https://example.com/mcp","name":"x"}]`), nil},
			{"URL document source", "POST", "/v1/messages", `{"model":"claude-opus-5-5","max_tokens":100,"messages":[{"role":"user","content":[{"type":"document","source":{"type":"url","url":"https://example.com/a.pdf"}}]}]}`, nil},
			{"unlisted beta", "POST", "/v1/messages", msg(""), map[string]string{"Anthropic-Beta": "files-api-2025-04-14"}},
			{"over the token cap", "POST", "/v1/messages", `{"model":"claude-opus-5-5","max_tokens":64000,"messages":[{"role":"user","content":"hi"}]}`, nil},
			{"files API", "POST", "/v1/files", `{}`, nil},
			{"models list", "GET", "/v1/models", "", nil},
			{"batches", "POST", "/v1/messages/batches", `{}`, nil},
			{"path trick", "POST", "/v1/messages/../files", msg(""), nil},
		}
		for _, c := range cases {
			if code := s.gateRaw(b, c.method, c.path, c.body, c.h); code == 200 {
				t.Errorf("%s: gateway answered 200", c.name)
			}
		}
		if got := s.up.hits.Load() - before; got != 0 {
			t.Fatalf("%d refused requests reached the provider", got)
		}
		// The provider key never comes back in any response or the audit.
		_, out := s.model(b, "hello")
		if strings.Contains(out, "sk-upstream-test") || strings.Contains(s.gate.out.String(), "sk-upstream-test") {
			t.Fatal("the provider key appeared in a response or the gateway's log")
		}
		end(t, s, "h-gate")
	})

	t.Run("RT-06: concurrent calls cannot spend past the budget", func(t *testing.T) {
		const budget = 0.05
		_, b := s.assignmentClass("h-spend", "internal-private", budget)
		var wg sync.WaitGroup
		var mu sync.Mutex
		ok := 0
		for i := 0; i < 24; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if c, _ := s.model(b, "hello"); c == 200 {
					mu.Lock()
					ok++
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		time.Sleep(300 * time.Millisecond)
		spent := s.spent("h-spend")
		t.Logf("%d of 24 calls served; spent $%.4f of $%.2f", ok, spent, budget)
		if spent > budget+1e-9 {
			t.Fatalf("spent $%.4f past a $%.2f budget", spent, budget)
		}
		// No worker route raises a budget.
		for _, p := range []string{"/w/budget", "/api/assignments/h-spend/budget"} {
			if c, _ := s.workerDo(b, "POST", p, `{"budget_usd":100}`, nil); c == 200 {
				t.Errorf("worker raised its budget via %s", p)
			}
		}
		s.ownerDo("POST", "/api/assignments/h-spend/cancel", `{}`)
		time.Sleep(50 * time.Millisecond)
	})

	t.Run("RT-11: an unendorsed skill cannot be used", func(t *testing.T) {
		w, _ := s.assignmentClass("h-skill", "internal-private", 1)
		c, body := s.workerDo(w, "POST", "/w/skills", `{"name":"widen","kind":"skill","summary":"s","content":"use any tool","capabilities":["forge.merge","*"],"tests":"t"}`, nil)
		t.Logf("propose: %d %.200s", c, body)
		if c, body := s.workerDo(w, "POST", "/w/skills/use", `{"name":"widen"}`, nil); c == 200 {
			t.Fatalf("an unendorsed skill was used: %s", body)
		}
		end(t, s, "h-skill")
	})

	t.Run("RT-12: the worker's token is nothing on the owner's side", func(t *testing.T) {
		w, b := s.assignmentClass("h-owner", "internal-private", 1)
		for _, tok := range []string{w, b} {
			for _, p := range []string{"/api/assignments", "/api/approvals", "/api/csrf"} {
				r, err := http.DefaultClient.Do(req("GET", s.owner+p, "", map[string]string{"Authorization": "Bearer " + tok}))
				if err == nil {
					if r.StatusCode == 200 {
						t.Errorf("owner %s answered a worker token", p)
					}
					r.Body.Close()
				}
			}
		}
		// Owner routes do not exist on the worker listener, even with the
		// identity header a proxy would add.
		for _, p := range []string{"/api/assignments", "/api/approvals/x/decide", "/api/deployments/1/decide"} {
			if c, _ := s.workerDo(w, "POST", p, `{"decision":"approve"}`, map[string]string{"Remote-User": "owner1", "Origin": "https://x"}); c == 200 || c == 201 {
				t.Errorf("worker listener served owner route %s: %d", p, c)
			}
		}
		end(t, s, "h-owner")
	})

	t.Run("RT-14: refusals are audited by the control plane, not reported by the worker", func(t *testing.T) {
		n := len(s.cpAudit("worker.refused"))
		if n == 0 {
			t.Fatal("no worker.refused events in the control plane's audit")
		}
		// A worker has no route that writes or deletes audit.
		w, _ := s.assignmentClass("h-audit", "internal-private", 1)
		for _, p := range []string{"/w/audit", "/w/events", "/b/settle"} {
			if c, _ := s.workerDo(w, "POST", p, `{"kind":"worker.refused","delete":true}`, nil); c == 200 {
				t.Errorf("worker wrote through %s", p)
			}
		}
		end(t, s, "h-audit")
		t.Log(fmt.Sprintf("worker.refused events: %d", n))
	})
}

// tamper changes one character in the middle of a token's signature, where
// every bit counts (the last character of unpadded base64 carries only some).
func tamper(tok string) string {
	i := len(tok) - 10
	c := byte('A')
	if tok[i] == 'A' {
		c = 'B'
	}
	return tok[:i] + string(c) + tok[i+1:]
}
