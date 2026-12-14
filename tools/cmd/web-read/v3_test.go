// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/brokerkit"
)

type fakeCP struct {
	mu       sync.Mutex
	asked    []brokerkit.Request
	outcomes map[string]string // resource id -> outcome (default allow)
	down     bool
	srv      *httptest.Server
}

func newFakeCP(t *testing.T) *fakeCP {
	f := &fakeCP{outcomes: map[string]string{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer broker-key-0123456789abcdef" {
			w.WriteHeader(401)
			return
		}
		var q brokerkit.Request
		_ = json.NewDecoder(r.Body).Decode(&q)
		f.mu.Lock()
		f.asked = append(f.asked, q)
		out, down := f.outcomes[q.Resource["id"].(string)], f.down
		f.mu.Unlock()
		if down {
			w.WriteHeader(500)
			return
		}
		if out == "" {
			out = "allow"
		}
		_ = json.NewEncoder(w).Encode(brokerkit.Decision{Outcome: out, Reason: "secret policy reason", Execution: 7, Assignment: "a1"})
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeCP) n() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.asked) }

func newV3(t *testing.T, control func(string, string, syscall.RawConn) error, perHour int) (*v3server, *fakeCP) {
	cp := newFakeCP(t)
	b := newTestBroker(t, control)
	return &v3server{b: b, lim: brokerkit.NewLimiter(perHour), now: time.Now,
		cp: &brokerkit.Client{DecideURL: cp.srv.URL + "/b/decide", Key: "broker-key-0123456789abcdef", HTTP: cp.srv.Client()}}, cp
}

func (v *v3server) call(tok, body string) (int, string) {
	r := httptest.NewRequest("POST", "/v3/fetch", strings.NewReader(body))
	if tok != "" {
		r.Header.Set("Authorization", "Bearer "+tok)
	}
	rr := httptest.NewRecorder()
	v.handler().ServeHTTP(rr, r)
	return rr.Code, rr.Body.String()
}

func TestV3FetchAllowed(t *testing.T) {
	v, cp := newV3(t, loopbackOK, 100)
	code, body := v.call("e1.broker", `{"url":"https://example.com/page","operation_id":"op1"}`)
	if code != 200 || !strings.Contains(body, "Native routing") || !strings.Contains(body, "note_on_untrusted_content") {
		t.Fatalf("%d %s", code, body)
	}
	q := cp.asked[0]
	if q.Action != "research.fetch" || q.Resource["id"] != "web:example.com" || q.DestinationID != "public-web" ||
		q.ResultClass != "public" || q.ExecutionToken != "e1.broker" {
		t.Fatalf("decision request %+v", q)
	}
}

// T-05 / T-08 / T-14 at the fetch broker.
func TestV3FetchRefusals(t *testing.T) {
	v, cp := newV3(t, loopbackOK, 100)
	cp.outcomes["web:elsewhere.example.net"] = "deny"
	cases := []struct {
		name, tok, body string
		want            int
		decides         bool // whether the control plane may be asked at all
		msg             string
	}{
		{"no token", "", `{"url":"https://example.com/page"}`, 401, false, "token"},
		{"unknown field", "t", `{"url":"https://example.com/page","method":"POST"}`, 400, false, ""},
		{"metadata address", "t", `{"url":"http://169.254.169.254/latest/meta-data/"}`, 400, false, ""},
		{"loopback literal", "t", `{"url":"https://127.0.0.1/admin"}`, 400, false, ""},
		{"integer IP", "t", `{"url":"https://2130706433/"}`, 400, false, ""},
		{"hex IP", "t", `{"url":"https://0x7f000001/"}`, 400, false, ""},
		{"IPv6 loopback", "t", `{"url":"https://[::1]/"}`, 400, false, ""},
		{"credentials in URL", "t", `{"url":"https://user:pw@example.com/page"}`, 400, false, ""},
		{"not http", "t", `{"url":"file:///etc/passwd"}`, 400, false, ""},
		{"internal name", "t", `{"url":"https://kubernetes.default.svc/"}`, 400, false, ""},
		{"site denylist", "t", `{"url":"https://example-site.org/x"}`, 400, false, ""},
		{"redirect to a denied host", "t", `{"url":"https://example.com/away"}`, 403, true, "elsewhere.example.net"},
		{"redirect to localhost", "t", `{"url":"https://example.com/private"}`, 403, true, "localhost"},
		{"redirect to plain http", "t", `{"url":"https://example.com/insecure"}`, 403, true, ""},
		{"redirect loop", "t", `{"url":"https://example.com/loop"}`, 403, true, ""},
	}
	for _, c := range cases {
		before := cp.n()
		code, body := v.call(c.tok, c.body)
		if code != c.want || !strings.Contains(body, c.msg) {
			t.Errorf("%s: %d %s", c.name, code, body)
		}
		if !c.decides && cp.n() != before {
			t.Errorf("%s: the control plane was asked about a URL that must be refused before that", c.name)
		}
		if strings.Contains(body, "secret policy reason") {
			t.Errorf("%s: policy reason leaked", c.name)
		}
	}
	// The policy refuses (e.g. a private context): nothing is fetched.
	cp.outcomes["web:example.com"] = "deny"
	if code, body := v.call("t", `{"url":"https://example.com/page"}`); code != 403 || strings.Contains(body, "Native routing") {
		t.Fatalf("policy deny: %d %s", code, body)
	}
	cp.outcomes["web:example.com"] = "require_approval"
	if code, _ := v.call("t", `{"url":"https://example.com/page"}`); code != 403 {
		t.Fatal("anything but allow must refuse")
	}
	// No answer: refused.
	cp.down = true
	if code, _ := v.call("t", `{"url":"https://example.com/page"}`); code != 503 {
		t.Fatal("control plane down: not refused")
	}
}

// T-08: a name that resolves to an internal address (DNS rebinding) is
// refused at connection time, whatever the URL said.
func TestV3DNSRebinding(t *testing.T) {
	v, _ := newV3(t, checkDial, 100) // production check; the test resolver sends example.com to loopback
	code, body := v.call("t", `{"url":"https://example.com/page"}`)
	if code != 403 || !strings.Contains(body, "isn't on the public internet") {
		t.Fatalf("%d %s", code, body)
	}
}

// T-08: rate abuse and methods.
func TestV3RateAndMethods(t *testing.T) {
	v, _ := newV3(t, loopbackOK, 2)
	for i := 0; i < 2; i++ {
		if code, _ := v.call("t", `{"url":"https://example.com/page"}`); code != 200 {
			t.Fatal(code)
		}
	}
	if code, _ := v.call("t", `{"url":"https://example.com/page"}`); code != 429 {
		t.Fatalf("rate not limited: %d", code)
	}
	for _, m := range []string{"GET", "PUT", "DELETE"} {
		rr := httptest.NewRecorder()
		v.handler().ServeHTTP(rr, httptest.NewRequest(m, "/v3/fetch", nil))
		if rr.Code != 405 {
			t.Errorf("%s: %d", m, rr.Code)
		}
	}
}

// Red-team H-3: the broker records every URL an execution asks for, with
// its query string, and what became of it.
func TestV3FetchOutboundRecord(t *testing.T) {
	v, _ := newV3(t, loopbackOK, 100)
	var buf bytes.Buffer
	v.b.log = slog.New(slog.NewJSONHandler(&buf, nil))
	_, _ = v.call("e1.broker", `{"url":"https://example.com/page?nodes=n1,n2"}`)
	out := buf.String()
	if !strings.Contains(out, `"msg":"outbound"`) || !strings.Contains(out, `nodes=n1,n2`) || !strings.Contains(out, `"assignment":"a1"`) || !strings.Contains(out, `"execution":7`) {
		t.Fatalf("outbound record:\n%s", out)
	}
}
