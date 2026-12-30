// SPDX-License-Identifier: Apache-2.0

// Package e2e runs the real familiar-control and model-gate binaries
// together (M1.2 A6): a fake Kubernetes/Prometheus lets the provisioner mint
// real execution tokens, and a fake Anthropic upstream lets the gate run.
// Standard library only; `go test` builds both binaries.
package e2e

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var bins string // built binaries

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "familiar-e2e-bin")
	if err != nil {
		panic(err)
	}
	for mod, bin := range map[string]string{"../controlplane": "./cmd/familiar-control", "../model-gate": ".", "../tools": "./cmd/web-search"} {
		name := filepath.Base(bin)
		if bin == "." {
			name = "model-gate"
		}
		c := exec.Command("go", "build", "-o", filepath.Join(dir, name), bin)
		c.Dir, c.Stderr = mod, os.Stderr
		c.Env = append(os.Environ(), "GOWORK=off")
		if err := c.Run(); err != nil {
			panic(err)
		}
	}
	bins = dir
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// ---------- fakes ----------

type cluster struct {
	mu sync.Mutex
	// finishVerifiers: verifier pods (v-…) report a finished verify step
	// with exit 0 and verifyLog as its output (the screenshot demo).
	finishVerifiers bool
	verifyLog       string
	secrets         map[string]map[string]any
	pods            map[string]map[string]any
	srv             *httptest.Server
}

func newCluster(t *testing.T) *cluster {
	c := &cluster{secrets: map[string]map[string]any{}, pods: map[string]map[string]any{}}
	c.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		send := func(code int, v any) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(v)
		}
		now := float64(time.Now().Unix())
		vec := func(v float64, m map[string]string) any {
			return map[string]any{"status": "success", "data": map[string]any{"resultType": "vector",
				"result": []any{map[string]any{"metric": m, "value": []any{now, fmt.Sprint(v)}}}}}
		}
		if r.URL.Path == "/prom/api/v1/query_range" {
			// Resource history (ADR-0008): one Deployment pod's ownership
			// and a steady value for every other series.
			q := r.URL.Query()
			start, _ := strconv.ParseInt(q.Get("start"), 10, 64)
			end, _ := strconv.ParseInt(q.Get("end"), 10, 64)
			step, _ := strconv.ParseInt(q.Get("step"), 10, 64)
			m := map[string]string{"namespace": "shop", "pod": "web-aaa-1", "container": "web"}
			switch qq := q.Get("query"); {
			case strings.Contains(qq, "kube_replicaset_owner"):
				m = map[string]string{"namespace": "shop", "replicaset": "web-aaa", "owner_kind": "Deployment", "owner_name": "web"}
			case strings.Contains(qq, "kube_pod_owner"):
				m = map[string]string{"namespace": "shop", "pod": "web-aaa-1", "owner_kind": "ReplicaSet", "owner_name": "web-aaa"}
			}
			var vals []any
			for ts := start; ts <= end && step > 0; ts += step {
				vals = append(vals, []any{float64(ts), "134217728"})
			}
			send(200, map[string]any{"status": "success", "data": map[string]any{"resultType": "matrix",
				"result": []any{map[string]any{"metric": m, "values": vals}}}})
			return
		}
		if strings.HasPrefix(r.URL.Path, "/prom/api/v1/query") {
			q := r.URL.Query().Get("query")
			switch {
			case strings.Contains(q, "kube_pod_status_phase"):
				send(200, vec(1, map[string]string{"namespace": "x", "pod": "p"}))
			case strings.Contains(q, "kube_pod_container_resource_requests") && !strings.Contains(q, "init"):
				send(200, vec(8<<30, map[string]string{"namespace": "x", "pod": "p"}))
			case strings.Contains(q, "allocatable"):
				send(200, vec(32<<30, map[string]string{}))
			case strings.Contains(q, "up{"):
				send(200, vec(1, map[string]string{}))
			case strings.Contains(q, "kube_node_status_condition"):
				send(200, vec(0, map[string]string{}))
			case strings.Contains(q, "timestamp"):
				send(200, vec(2, map[string]string{}))
			case strings.Contains(q, "MemAvailable"):
				send(200, vec(0.4, map[string]string{}))
			default:
				send(200, map[string]any{"status": "success", "data": map[string]any{"resultType": "vector", "result": []any{}}})
			}
			return
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.finishVerifiers && r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/pods/v-") {
			if strings.HasSuffix(r.URL.Path, "/log") {
				w.Header().Set("Content-Type", "text/plain")
				_, _ = io.WriteString(w, c.verifyLog)
				return
			}
			exit0 := map[string]any{"terminated": map[string]any{"exitCode": 0}}
			send(200, map[string]any{"status": map[string]any{"phase": "Succeeded",
				"initContainerStatuses": []any{map[string]any{"name": "fetch", "state": exit0}},
				"containerStatuses":     []any{map[string]any{"name": "verify", "state": exit0}}}})
			return
		}
		kind := "secrets"
		if strings.Contains(r.URL.Path, "/pods") {
			kind = "pods"
		}
		store := c.secrets
		if kind == "pods" {
			store = c.pods
		}
		switch r.Method {
		case http.MethodPost:
			var o map[string]any
			_ = json.NewDecoder(r.Body).Decode(&o)
			store[o["metadata"].(map[string]any)["name"].(string)] = o
			send(201, o)
		case http.MethodDelete:
			delete(store, r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:])
			send(200, map[string]any{})
		default:
			items := []any{}
			for n, p := range c.pods {
				phase := "Running"
				if c.finishVerifiers && strings.HasPrefix(n, "v-") {
					phase = "Succeeded"
				}
				items = append(items, map[string]any{"metadata": map[string]any{"name": n, "labels": p["metadata"].(map[string]any)["labels"]}, "status": map[string]any{"phase": phase}})
			}
			send(200, map[string]any{"items": items})
		}
	}))
	t.Cleanup(c.srv.Close)
	return c
}

// brokerToken waits for the provisioner's Secret for an assignment.
func (c *cluster) tokens(t *testing.T, assignment string) (worker, broker string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		for _, s := range c.secrets {
			labels := s["metadata"].(map[string]any)["labels"].(map[string]any)
			if labels["familiar/assignment"] == assignment {
				d := s["data"].(map[string]any)
				w, _ := base64.StdEncoding.DecodeString(d["worker"].(string))
				b, _ := base64.StdEncoding.DecodeString(d["broker"].(string))
				c.mu.Unlock()
				return string(w), string(b)
			}
		}
		c.mu.Unlock()
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("no worker started for %s", assignment)
	return "", ""
}

// upstream is a fake Anthropic API; the behaviour per request comes from
// the prompt text ("SLOW" holds the stream open, "CUT" ends it early).
type upstream struct {
	srv     *httptest.Server
	release chan struct{}
	hits    atomic.Int64 // requests that reached the provider
}

func newUpstream(t *testing.T) *upstream {
	u := &upstream{release: make(chan struct{})}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.hits.Add(1)
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get("X-Api-Key") != "sk-upstream-test" {
			w.WriteHeader(401)
			return
		}
		start := `data: {"type":"message_start","message":{"model":"claude-opus-5-5","usage":{"input_tokens":1000,"output_tokens":1}}}` + "\n\n"
		switch {
		case bytes.Contains(body, []byte("SLOW")):
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, start)
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
			case <-u.release:
			}
		case bytes.Contains(body, []byte("CUT")):
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, start) // and the connection ends: no message_stop
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"m","type":"message","model":"claude-opus-5-5","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1000,"output_tokens":500}}`)
		}
	}))
	t.Cleanup(func() { close(u.release); u.srv.Close() })
	return u
}

// ---------- the two binaries ----------

func freePort(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

type proc struct {
	cmd *exec.Cmd
	out *syncBuf
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func start(t *testing.T, name string, args ...string) *proc {
	t.Helper()
	return startEnv(t, name, nil, args...)
}

func startEnv(t *testing.T, name string, env []string, args ...string) *proc {
	t.Helper()
	p := &proc{cmd: exec.Command(filepath.Join(bins, name), args...), out: &syncBuf{}}
	if env != nil {
		p.cmd.Env = append(os.Environ(), env...)
	}
	p.cmd.Stdout, p.cmd.Stderr = p.out, p.out
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.stop() })
	return p
}

func (p *proc) stop() {
	if p.cmd.Process != nil {
		_ = p.cmd.Process.Kill()
		_, _ = p.cmd.Process.Wait()
	}
}

func waitHTTP(t *testing.T, url string) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if r, err := http.Get(url); err == nil {
			r.Body.Close()
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("%s never came up", url)
}

const (
	gateBrokerKey   = "e2e-gate-broker-key-0123456789"
	searchBrokerKey = "e2e-search-broker-key-0123456789"
)

type stack struct {
	t                        *testing.T
	dir                      string
	cluster                  *cluster
	up                       *upstream
	cp, gate                 *proc
	cpArgs                   []string
	owner, gateURL, cpHealth string
	workerURL                string
	csrf                     string
	search                   *proc
	searchURL                string
	searxHits                atomic.Int64
}

func newStack(t *testing.T) *stack {
	s := &stack{t: t, dir: t.TempDir(), cluster: newCluster(t), up: newUpstream(t)}
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	w := func(name, content string) string {
		p := filepath.Join(s.dir, name)
		must(os.MkdirAll(filepath.Dir(p), 0o700))
		must(os.WriteFile(p, []byte(content), 0o600))
		return p
	}
	sum := sha256.Sum256([]byte(gateBrokerKey))
	ssum := sha256.Sum256([]byte(searchBrokerKey))
	policy := `{"version":"e2e-1","resource_attributes":{},"grant_params":{},"heavy_actions":["sandbox.start"],
 "transfer_actions":["model.invoke"],"data":{"admission":{"max_memory_requested_frac":0.92,"max_memory_used_frac":0.85,"max_metrics_age_seconds":120}},
 "templates":[{"id":"tmpl-reasoning","actions":["model.invoke","research.search"]}],
 "destinations":[{"id":"frontier-api","kind":"model","max_class":"internal-private","enabled":true},
   {"id":"public-search","kind":"search","max_class":"internal-shareable","enabled":true}],
 "skills":[],"grants":[{"id":"g1","project":"e2e","responsibility":"*","authority":"A1","actions":["model.invoke","research.search"],"resources":["model:*","search:*"]}],
 "conditions":{},"rules":[{"id":"models","actions":["model.invoke","research.search"],"effect":"allow"}]}`
	ownerAddr, workerAddr, brokerAddr, health := freePort(t), freePort(t), freePort(t), freePort(t)
	s.cpArgs = []string{"-db", filepath.Join(s.dir, "state", "c.db"), "-witness-file", filepath.Join(s.dir, "wit", "w"),
		"-policy", w("policy.json", policy), "-health", health, "-owner-listen", ownerAddr, "-worker-listen", workerAddr,
		"-broker-listen", brokerAddr, "-brokers-file", w("brokers.json", `{"brokers":[{"name":"model-gate","token_sha256":"`+hex.EncodeToString(sum[:])+`","actions":["model.invoke"]},`+
			`{"name":"web-search","token_sha256":"`+hex.EncodeToString(ssum[:])+`","actions":["research.search"]}]}`),
		"-owner", "owner1", "-origin", "https://x", "-exec-key-file", w("exec.key", strings.Repeat("e", 48)), "-csrf-key-file", w("csrf.key", strings.Repeat("c", 48)),
		"-node", "n1", "-prom-url", s.cluster.srv.URL + "/prom", "-kube-api", s.cluster.srv.URL, "-kube-token-file", "",
		"-worker-image", "ghcr.io/runlevel-six/familiar-worker@sha256:" + strings.Repeat("ab", 32), "-tick", "200ms", "-admission-interval", "500ms"}
	s.owner, s.cpHealth, s.workerURL = "http://"+ownerAddr, "http://"+health, "http://"+workerAddr
	s.cpArgs = append(s.cpArgs, "-monthly-usd=40") // last: tests read the first arguments by position
	s.cp = start(t, "familiar-control", s.cpArgs...)
	waitHTTP(t, s.cpHealth+"/livez")

	gateAddr := freePort(t)
	cfg := map[string]any{
		"upstream": s.up.srv.URL, "state_file": filepath.Join(s.dir, "gate", "state.json"),
		"prices": map[string]any{"claude-opus-5-5": map[string]float64{"input": 4, "output": 20, "cache_read": 0.2, "cache_write_5m": 5, "cache_write_1h": 8}},
		"roles": []any{map[string]any{"name": "v3-reasoning", "listen": gateAddr, "key_file": w("gate/upstream.key", "sk-upstream-test"),
			"models": []string{"claude-opus-5-5"}, "max_tokens_per_request": 8000, "allowed_betas": []string{},
			"hourly_usd": 100, "daily_usd": 100, "execution_tokens": true}},
		"control_plane": map[string]any{"decide_url": "http://" + brokerAddr + "/b/decide", "broker_key_file": w("gate/broker.key", gateBrokerKey),
			"destination": "frontier-api", "live_check_seconds": 1},
	}
	b, _ := json.Marshal(cfg)
	s.gateURL = "http://" + gateAddr
	s.gate = start(t, "model-gate", "-config", w("gate/config.json", string(b)))
	waitHTTP(t, s.gateURL+"/")

	// The real web-search broker in v3-only mode, in front of a fake SearXNG
	// that counts what reaches it.
	searx := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		s.searxHits.Add(1)
		rw.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(rw, `{"results":[{"title":"Result","url":"https://example.com/a","content":"snippet"}]}`)
	}))
	t.Cleanup(searx.Close)
	searchAddr := freePort(t)
	s.searchURL = "http://" + searchAddr
	s.search = startEnv(t, "web-search", []string{"V3_ONLY=true", "V3_DECIDE_URL=http://" + brokerAddr + "/b/decide",
		"V3_BROKER_KEY_FILE=" + w("search/broker.key", searchBrokerKey), "V3_LISTEN=" + searchAddr, "SEARXNG_URL=" + searx.URL})
	waitHTTP(t, s.searchURL+"/")
	return s
}

// searchAs runs a v3 search with an execution's broker token.
func (s *stack) searchAs(tok, q string) int {
	r, err := http.DefaultClient.Do(req("POST", s.searchURL+"/v3/search", fmt.Sprintf(`{"query":%q}`, q),
		map[string]string{"Authorization": "Bearer " + tok, "Content-Type": "application/json"}))
	if err != nil {
		return 0
	}
	r.Body.Close()
	return r.StatusCode
}

func (s *stack) ownerDo(method, path, body string) (int, map[string]any) {
	if s.csrf == "" {
		r, err := http.DefaultClient.Do(req("GET", s.owner+"/api/csrf", "", map[string]string{"Remote-User": "owner1"}))
		if err == nil {
			var m map[string]string
			_ = json.NewDecoder(r.Body).Decode(&m)
			r.Body.Close()
			s.csrf = m["token"]
		}
	}
	r, err := http.DefaultClient.Do(req(method, s.owner+path, body, map[string]string{"Remote-User": "owner1", "Origin": "https://x",
		"X-CSRF-Token": s.csrf, "Content-Type": "application/json"}))
	if err != nil {
		s.t.Fatal(err)
	}
	defer r.Body.Close()
	var m map[string]any
	_ = json.NewDecoder(r.Body).Decode(&m)
	return r.StatusCode, m
}

func req(method, u, body string, h map[string]string) *http.Request {
	r, _ := http.NewRequest(method, u, strings.NewReader(body))
	for k, v := range h {
		r.Header.Set(k, v)
	}
	return r
}

// assignment creates and starts one; returns the worker and broker tokens.
func (s *stack) assignment(id string, budget float64) (string, string) {
	return s.assignmentClass(id, "internal-private", budget)
}

func (s *stack) assignmentClass(id, class string, budget float64) (string, string) {
	s.t.Helper()
	code, b := s.ownerDo("POST", "/api/assignments", fmt.Sprintf(`{"id":%q,"project":"e2e","context_class":%q,"objective":"e2e",
	 "deadline_hours":1,"budget_usd":%v,"scope":{"actions":["model.invoke","research.search"],"resources":["model:*","search:*"]}}`, id, class, budget))
	if code != 201 {
		s.t.Fatalf("create %s: %d %v", id, code, b)
	}
	return s.cluster.tokens(s.t, id)
}

func (s *stack) spent(id string) float64 {
	_, m := s.ownerDo("GET", "/api/assignments/"+id, "")
	return m["assignment"].(map[string]any)["SpentUSD"].(float64)
}

func (s *stack) model(tok, prompt string) (int, string) {
	body := fmt.Sprintf(`{"model":"claude-opus-5-5","max_tokens":1000,"stream":%v,"messages":[{"role":"user","content":%q}]}`,
		strings.Contains(prompt, "SLOW") || strings.Contains(prompt, "CUT"), prompt)
	r, err := http.DefaultClient.Do(req("POST", s.gateURL+"/v1/messages", body, map[string]string{"X-Api-Key": tok, "Content-Type": "application/json"}))
	if err != nil {
		return 0, err.Error()
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return r.StatusCode, string(b)
}

// gateAudit returns the gate's audit lines.
func (s *stack) gateAudit() []map[string]any {
	var out []map[string]any
	sc := bufio.NewScanner(strings.NewReader(s.gate.out.String()))
	for sc.Scan() {
		var m map[string]any
		if json.Unmarshal(sc.Bytes(), &m) == nil && m["msg"] == "request" {
			out = append(out, m)
		}
	}
	return out
}

var _ = url.Values{}

// auditFor waits for the gateway's newest audit record for an assignment
// (the gateway writes it after the client has seen the stream end).
func (s *stack) auditFor(t *testing.T, assignment string) map[string]any {
	t.Helper()
	for i := 0; i < 50; i++ {
		a := s.gateAudit()
		for j := len(a) - 1; j >= 0; j-- {
			if a[j]["assignment"] == assignment {
				return a[j]
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("no gateway audit for %s", assignment)
	return nil
}
