// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/denylist"
	"github.com/runlevel-six/familiar/tools/internal/mcp"
	"github.com/runlevel-six/familiar/tools/internal/webtoken"
	"github.com/runlevel-six/familiar/tools/internal/worktoken"
)

var key = []byte(strings.Repeat("k", 32))

type fakeSearx struct {
	mu      sync.Mutex
	queries []string
	headers http.Header
	status  int
	body    string
}

func (f *fakeSearx) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queries = append(f.queries, r.URL.RawQuery)
	f.headers = r.Header.Clone()
	if f.status != 0 {
		w.WriteHeader(f.status)
		return
	}
	_, _ = w.Write([]byte(f.body))
}

const goodAnswer = `{"query":"x","results":[
 {"url":"https://docs.cilium.io/en/stable/network/","title":"Routing — Cilium\n docs","content":"Native routing\u0007 and encapsulation...","engine":"duckduckgo","engines":["duckduckgo","bing"],"publishedDate":null},
 {"url":"https://docs.cilium.io/en/stable/network/","title":"duplicate","content":"dup","engine":"bing"},
 {"url":"javascript:alert(1)","title":"bad scheme","content":"x","engine":"bing"},
 {"url":"https://user:pw@example.net/","title":"user info","content":"x","engine":"bing"},
 {"url":"http://example.com/a","title":"plain http","content":"ok","engine":"brave","publishedDate":"2026-11-02T00:00:00"}
],"suggestions":["cilium native routing"],"unresponsive_engines":[]}`

func setup(t *testing.T) (*searcher, *fakeSearx) {
	t.Helper()
	f := &fakeSearx{body: goodAnswer}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return &searcher{base: srv.URL, http: srv.Client(), key: key, now: time.Now, perHour: 3, used: map[string][]time.Time{}}, f
}

func claims(profile string) webtoken.Claims {
	return webtoken.Claims{Session: "s20261211-a1b2c3d4", Project: "platform-upkeep", Item: "2026-12-11-cilium-routing",
		Profile: profile, Exp: time.Now().Add(time.Hour).Unix()}
}

func ctxFor(c webtoken.Claims) context.Context {
	return mcp.WithPrincipal(context.Background(), mcp.Principal{ID: c.Session, Value: c})
}

func TestAuthenticate(t *testing.T) {
	s, _ := setup(t)
	req := func(h string) *http.Request {
		r := httptest.NewRequest("POST", "/mcp", nil)
		if h != "" {
			r.Header.Set("Authorization", h)
		}
		return r
	}
	for _, p := range []string{webtoken.ProfileResearch, webtoken.ProfileDesignPublic} {
		tok, _ := webtoken.Sign(key, claims(p))
		if _, err := s.authenticate(req("Bearer " + tok)); err != nil {
			t.Errorf("%s refused: %v", p, err)
		}
	}
	// Private design sessions never search.
	dt, _ := webtoken.Sign(key, claims(webtoken.ProfileDesign))
	if _, err := s.authenticate(req("Bearer " + dt)); err == nil {
		t.Error("design token accepted")
	}
	// A work token under the same key is not a web token.
	wt, _ := worktoken.Sign(key, worktoken.Claims{Session: "s20261211-a1b2c3d4", Project: "platform-upkeep",
		Item: "2026-12-11-cilium-routing", Profile: worktoken.ProfilePlan, Exp: time.Now().Add(time.Hour).Unix()})
	for _, h := range []string{"", "Bearer ", "Basic abc", "Bearer " + wt} {
		if _, err := s.authenticate(req(h)); err == nil {
			t.Errorf("%q accepted", h)
		}
	}
}

func TestSearchShapesResults(t *testing.T) {
	s, f := setup(t)
	out, err := s.search(ctxFor(claims(webtoken.ProfileResearch)), searchIn{Query: "  cilium native routing  ", TimeRange: "year"})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(out)
	var got struct {
		Query   string   `json:"query"`
		Results []result `json:"results"`
		Sugg    []string `json:"suggestions"`
		Note    string   `json:"note_on_untrusted_content"`
	}
	_ = json.Unmarshal(b, &got)
	if got.Query != "cilium native routing" || got.Note == "" || len(got.Sugg) != 1 {
		t.Fatalf("%s", b)
	}
	if len(got.Results) != 2 {
		t.Fatalf("want the first https link and the http one (no duplicate, no javascript:, no user info): %s", b)
	}
	r := got.Results[0]
	if r.Title != "Routing — Cilium docs" || r.Snippet != "Native routing and encapsulation..." || r.Site != "docs.cilium.io" || len(r.Engines) != 2 {
		t.Errorf("first: %+v", r)
	}
	if got.Results[1].Published != "2026-11-02T00:00:00" {
		t.Errorf("second: %+v", got.Results[1])
	}
	if f.headers.Get("Accept-Language") == "" || !strings.HasPrefix(f.headers.Get("User-Agent"), "familiar-web-search/") || !strings.Contains(f.headers.Get("Accept-Encoding"), "gzip") {
		t.Errorf("SearXNG's bot detection would refuse these headers: %v", f.headers)
	}
	q := f.queries[0]
	for _, want := range []string{"format=json", "q=cilium+native+routing", "time_range=year", "pageno=1"} {
		if !strings.Contains(q, want) {
			t.Errorf("SearXNG query %q lacks %s", q, want)
		}
	}
}

func TestQueriesThatMayNotLeave(t *testing.T) {
	s, f := setup(t)
	dir := t.TempDir()
	file := dir + "/denylist"
	if err := os.WriteFile(file, []byte("# site terms\nzorbhost\nexample-lan.test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.deny = denylist.Load(file)
	ctx := ctxFor(claims(webtoken.ProfileResearch))
	for _, q := range []string{"", "   ", strings.Repeat("a", maxQuery+1), "tab\tok but bell\a", "ceph on Zorbhost", "why is example-lan.test slow"} {
		_, err := s.search(ctx, searchIn{Query: q})
		var te *mcp.ToolError
		if !errors.As(err, &te) {
			t.Errorf("%q: %v", q, err)
		}
	}
	if len(f.queries) != 0 {
		t.Fatalf("a refused query reached SearXNG: %v", f.queries)
	}
	// Whole words only, as check-private.sh: zorbhostess is another word.
	if _, err := s.search(ctx, searchIn{Query: "zorbhostess recipes"}); err != nil {
		t.Errorf("substring refused: %v", err)
	}
	// A list that's configured but unreadable refuses everything.
	s.deny = denylist.Load(dir + "/missing")
	_, err := s.search(ctx, searchIn{Query: "cilium"})
	var te *mcp.ToolError
	if !errors.As(err, &te) || te.Outcome != "denylist_unreadable" {
		t.Errorf("unreadable list: %v", err)
	}
}

func TestArguments(t *testing.T) {
	s, f := setup(t)
	ctx := ctxFor(claims(webtoken.ProfileResearch))
	for _, in := range []searchIn{{Query: "x", Limit: 21}, {Query: "x", Limit: -1}, {Query: "x", Page: 6}, {Query: "x", TimeRange: "decade"}} {
		if _, err := s.search(ctx, in); err == nil {
			t.Errorf("%+v accepted", in)
		}
	}
	if len(f.queries) != 0 {
		t.Fatal("bad arguments reached SearXNG")
	}
	if _, err := s.search(context.Background(), searchIn{Query: "x"}); err == nil {
		t.Error("no session accepted")
	}
}

func TestRateLimitPerSession(t *testing.T) {
	s, _ := setup(t)
	now := time.Now()
	s.now = func() time.Time { return now }
	a, b := claims(webtoken.ProfileResearch), claims(webtoken.ProfileResearch)
	b.Session = "s20261211-ffffffff"
	for i := 0; i < 3; i++ {
		if _, err := s.search(ctxFor(a), searchIn{Query: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	_, err := s.search(ctxFor(a), searchIn{Query: "x"})
	var te *mcp.ToolError
	if !errors.As(err, &te) || te.Outcome != "rate_limited" {
		t.Fatalf("fourth search: %v", err)
	}
	if _, err := s.search(ctxFor(b), searchIn{Query: "x"}); err != nil {
		t.Errorf("another session limited: %v", err)
	}
	now = now.Add(61 * time.Minute)
	if _, err := s.search(ctxFor(a), searchIn{Query: "x"}); err != nil {
		t.Errorf("after an hour: %v", err)
	}
}

func TestSearxFailures(t *testing.T) {
	s, f := setup(t)
	ctx := ctxFor(claims(webtoken.ProfileResearch))
	f.status = 429
	if _, err := s.search(ctx, searchIn{Query: "x"}); err == nil || !strings.Contains(err.Error(), "429") {
		t.Errorf("429: %v", err)
	}
	f.status, f.body = 0, "<html>not json</html>"
	if _, err := s.search(ctx, searchIn{Query: "y"}); err == nil {
		t.Error("HTML accepted")
	}
	f.body = `{"results":[],"unresponsive_engines":[["bing","timeout"]]}`
	out, err := s.search(ctx, searchIn{Query: "z"})
	if err != nil || !strings.Contains(out.(map[string]any)["note"].(string), "didn't answer") {
		t.Errorf("empty: %v %v", out, err)
	}
}

func TestClean(t *testing.T) {
	if got := clean("a\x00b  c\n\td", 100); got != "a b c d" {
		t.Errorf("%q", got)
	}
	if got := clean(strings.Repeat("é", 10), 5); got != "éé…" {
		t.Errorf("cut mid-rune: %q", got)
	}
}

func TestMint(t *testing.T) {
	f := t.TempDir() + "/key"
	_ = os.WriteFile(f, key, 0o600)
	var b strings.Builder
	if err := mint([]string{"-key-file", f, "-session", "s20261211-a1b2c3d4", "-project", "platform-upkeep", "-item", "2026-12-11-gate-one"}, &b); err != nil {
		t.Fatal(err)
	}
	c, err := webtoken.Verify(key, strings.TrimSpace(b.String()), time.Now())
	if err != nil || c.Profile != webtoken.ProfileResearch {
		t.Fatalf("%+v %v", c, err)
	}
	if err := mint([]string{"-key-file", f, "-session", "s20261211-a1b2c3d4", "-project", "p", "-item", "2026-12-11-x", "-ttl", "25h"}, &b); err == nil {
		t.Error("25h minted")
	}
}
