// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/designtoken"
)

// ---------- Markdown: agent text must never become markup ----------

func TestRenderNeverEmitsAgentMarkup(t *testing.T) {
	evil := strings.Join([]string{
		`# Title <script>alert(1)</script>`,
		`<img src=x onerror=alert(1)>`,
		`Text with <b onclick="x">tags</b> and "quotes" & ampersands.`,
		`[click](javascript:alert(1)) [data](data:text/html,<script>1</script>) [rel](/etc/passwd)`,
		`[ok](https://example.com/a?b=1&c="2") **bold <i>** *em <u>*`,
		"`<script>inline</script>`",
		"```html\n<script>alert('fenced')</script>\n```",
		"```\"><script>\nx\n```",
		`| <script> | b |`, `| --- | --- |`, `| <img onerror=1> | **x** |`,
		`> quote <iframe src=//evil>`,
		`- item <svg onload=1>`, `  - nested <a href=javascript:1>x</a>`,
	}, "\n")
	out := render(evil)
	// The only tags allowed are the ones the renderer builds.
	allowed := map[string]bool{"h1": true, "p": true, "a": true, "strong": true, "em": true, "code": true, "pre": true,
		"table": true, "thead": true, "tbody": true, "tr": true, "th": true, "td": true, "blockquote": true, "ul": true, "ol": true, "li": true}
	for _, m := range regexp.MustCompile(`<(/?)([a-zA-Z0-9]+)`).FindAllStringSubmatch(out, -1) {
		if !allowed[strings.ToLower(m[2])] {
			t.Errorf("tag <%s> in output:\n%s", m[2], out)
		}
	}
	for _, bad := range []string{"javascript:", "onerror=", "onclick=", "onload=", `href="data:`, `href="/etc`} {
		// Escaped text may mention them, but never inside a tag.
		for _, tag := range regexp.MustCompile(`<[^>]*>`).FindAllString(out, -1) {
			if strings.Contains(strings.ToLower(tag), bad) {
				t.Errorf("%q inside tag %s", bad, tag)
			}
		}
	}
	if !strings.Contains(out, `<a href="https://example.com/a?b=1&amp;c=&#34;2&#34;" rel="noopener noreferrer nofollow" target="_blank">ok</a>`) {
		t.Errorf("good link missing:\n%s", out)
	}
	if !strings.Contains(out, "&lt;script&gt;alert(&#39;fenced&#39;)&lt;/script&gt;") {
		t.Errorf("fenced code not escaped:\n%s", out)
	}
}

func TestRenderStructure(t *testing.T) {
	out := render("# A\n\nPara one\ncontinues.\n\n- one\n- two\n  - two.a\n\n1. first\n2. second\n\n| x | y |\n| --- | :-: |\n| 1 | `2` |\n\n---\n")
	for _, want := range []string{"<h1>A</h1>", "<p>Para one continues.</p>", "<ul>\n<li>one</li>", "<li>two\n<ul>\n<li>two.a</li>",
		"<ol>\n<li>first</li>", "<th>x</th>", "<td><code>2</code></td>", "<hr>"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
}

// ---------- diff ----------

func TestDiff(t *testing.T) {
	d, ok := diff("a\nb\nc\nd", "a\nB\nc\nd\ne")
	if !ok {
		t.Fatal("not ok")
	}
	var got []string
	for _, l := range d {
		got = append(got, string(l.Op)+l.Text)
	}
	if strings.Join(got, "|") != " a|-b|+B| c| d|+e" {
		t.Errorf("got %v", got)
	}
}

// ---------- store ----------

func newStore(t *testing.T) *store {
	return &store{dir: t.TempDir(), now: time.Now, pending: map[string][]byte{}}
}

func TestStoreVersionsAndParts(t *testing.T) {
	st := newStore(t)
	if _, _, err := st.Save("runlevel-six/stormkeep", "Bad Name", "x", "", true); err == nil {
		t.Error("bad name accepted")
	}
	if _, _, err := st.Save("../x", "a", "x", "", true); err == nil {
		t.Error("bad repo accepted")
	}
	d, added, err := st.Save("runlevel-six/stormkeep", "almanac", "# v1\n", "first", true)
	if err != nil || !added || d.Latest().N != 1 {
		t.Fatalf("%v %v %+v", added, err, d)
	}
	if _, added, _ := st.Save("runlevel-six/stormkeep", "almanac", "# v1\n", "", true); added {
		t.Error("unchanged content made a version")
	}
	// In parts.
	if _, _, err := st.Save("runlevel-six/stormkeep", "almanac", "# v2 part one\n", "", false); err != nil {
		t.Fatal(err)
	}
	d, _, _ = st.Save("runlevel-six/stormkeep", "almanac", "part two\n", "", true)
	if _, c, _ := st.Content(d, 0); string(c) != "# v2 part one\npart two\n" || d.Latest().N != 2 {
		t.Errorf("parts joined wrong: %q", c)
	}
	if _, c, _ := st.Content(d, 1); string(c) != "# v1\n" {
		t.Errorf("v1 %q", c)
	}
	if _, _, err := st.Save("runlevel-six/stormkeep", "big", strings.Repeat("x", maxDraftBytes+1), "", true); err == nil {
		t.Error("oversize accepted")
	}
	l, _ := st.List()
	if len(l) != 1 {
		t.Errorf("list %d", len(l))
	}
}

// ---------- web ----------

type fakeTokens struct{}

func (fakeTokens) InstallationToken(_ context.Context, account string) (string, error) {
	return "ghs_pr_" + account, nil
}

type fakeGitHub struct {
	mu          sync.Mutex
	private     bool
	openPRs     int
	created     []map[string]any
	brokerReq   []map[string]string
	readsJSON   string
	upstreamDoc string
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	switch {
	case r.URL.Path == "/private-reads":
		_, _ = io.WriteString(w, f.readsJSON)
	case r.URL.Path == "/design":
		var in map[string]string
		_ = json.NewDecoder(r.Body).Decode(&in)
		f.brokerReq = append(f.brokerReq, in)
		out(map[string]any{"commit": strings.Repeat("c", 40), "branch": "familiar/design-almanac"})
	case r.Method == "GET" && r.URL.Path == "/repos/runlevel-six/stormkeep":
		out(map[string]any{"private": f.private, "default_branch": "master"})
	case r.Method == "GET" && r.URL.Path == "/repos/runlevel-six/stormkeep/pulls/10":
		out(map[string]any{"state": "closed", "merged": true})
	case r.Method == "GET" && r.URL.Path == "/repos/runlevel-six/stormkeep/contents/docs/designs/almanac.md":
		if f.upstreamDoc == "" {
			http.NotFound(w, r)
			return
		}
		out(map[string]any{"encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(f.upstreamDoc))})
	case r.Method == "GET" && r.URL.Path == "/repos/runlevel-six/stormkeep/pulls":
		if f.openPRs > 0 {
			out([]map[string]any{{"number": 7, "html_url": "https://github.com/runlevel-six/stormkeep/pull/7"}})
			return
		}
		out([]any{})
	case r.Method == "POST" && r.URL.Path == "/repos/runlevel-six/stormkeep/pulls":
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		f.created = append(f.created, in)
		f.openPRs++
		out(map[string]any{"number": 8, "html_url": "https://github.com/runlevel-six/stormkeep/pull/8"})
	default:
		http.Error(w, "unexpected "+r.Method+" "+r.URL.String(), 500)
	}
}

func setupWeb(t *testing.T) (*httptest.Server, *web, *fakeGitHub) {
	t.Helper()
	f := &fakeGitHub{readsJSON: `{"complete_since":"2026-12-05T20:00:00Z","reads":[]}`}
	gh := httptest.NewServer(f)
	t.Cleanup(gh.Close)
	st := newStore(t)
	pub := &publisher{routes: map[string]route{"runlevel-six/stormkeep": {Upstream: "runlevel-six/stormkeep", ForkOwner: "runlevel-six-builds"}},
		broker: gh.URL, designKey: []byte(strings.Repeat("d", 32)), pr: fakeTokens{}, api: gh.URL, http: gh.Client(), now: time.Now}
	pt, it, err := mustTemplates()
	if err != nil {
		t.Fatal(err)
	}
	wb := &web{st: st, pub: pub, owner: "owner", origin: "https://drafts.example.org", csrfKey: []byte("k"),
		repoRead: gh.URL, http: gh.Client(), log: slog.New(slog.NewTextHandler(io.Discard, nil)), metrics: newMetrics(),
		now: time.Now, pageTmpl: pt, indexTmpl: it}
	srv := httptest.NewServer(wb.handler())
	t.Cleanup(srv.Close)
	return srv, wb, f
}

func get(t *testing.T, srv *httptest.Server, path, user string) (int, string, http.Header) {
	t.Helper()
	req, _ := http.NewRequest("GET", srv.URL+path, nil)
	if user != "" {
		req.Header.Set("Remote-User", user)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header
}

var noRedirect = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func post(t *testing.T, srv *httptest.Server, path, user, origin string, form url.Values) (int, string, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", srv.URL+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Remote-User", user)
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	resp, err := noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header.Get("Location")
}

func TestWebOnlyForTheOwner(t *testing.T) {
	srv, wb, _ := setupWeb(t)
	_, _, _ = wb.st.Save("runlevel-six/stormkeep", "almanac", "# A\n", "", true)
	for _, user := range []string{"", "guest", "Owner"} {
		if code, _, _ := get(t, srv, "/d/runlevel-six/stormkeep/almanac", user); code != 403 {
			t.Errorf("user %q: %d", user, code)
		}
	}
	if code, body, _ := get(t, srv, "/healthz", ""); code != 200 || body != "ok\n" {
		t.Errorf("healthz: %d %q", code, body)
	}
	// Icons come without Remote-User (Authelia bypasses them): 404, not counted.
	if code, _, _ := get(t, srv, "/favicon.ico", ""); code != 404 {
		t.Errorf("favicon: %d", code)
	}
	var b strings.Builder
	wb.metrics.Write(&b)
	if !strings.Contains(b.String(), "drafts_web_denied_total 3") {
		t.Errorf("denied count should be 3 (the three bad users), not include the icon:\n%s", b.String())
	}
	code, body, h := get(t, srv, "/d/runlevel-six/stormkeep/almanac", "owner")
	if code != 200 || !strings.Contains(h.Get("Content-Security-Policy"), "default-src 'none'") || h.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("%d %v", code, h)
	}
	if !strings.Contains(body, "No private repositories were read through repo-read") {
		t.Errorf("reads notice missing")
	}
}

func TestPageEscapesAgentText(t *testing.T) {
	srv, wb, _ := setupWeb(t)
	_, _, _ = wb.st.Save("runlevel-six/stormkeep", "x", "# Hi\n\n<script>alert(1)</script>\n</textarea><script>2</script>\n", "<b>note</b>", true)
	_, _, _ = wb.st.Save("runlevel-six/stormkeep", "x", "# Hi\n\n<script>alert(3)</script>\n", "", true)
	for _, view := range []string{"rendered", "source", "diff"} {
		_, body, _ := get(t, srv, "/d/runlevel-six/stormkeep/x?view="+view+"&v=2", "owner")
		if strings.Contains(body, "<script>alert") || strings.Contains(body, "<script>2") || strings.Contains(body, "<b>note") {
			t.Errorf("%s view: unescaped agent text", view)
		}
		if n := strings.Count(body, "<script"); n != 1 { // only app.js
			t.Errorf("%s view: %d script tags", view, n)
		}
	}
	_, body, _ := get(t, srv, "/d/runlevel-six/stormkeep/x?v=1&view=source", "owner")
	if !strings.Contains(body, "&lt;/textarea&gt;&lt;script&gt;2") {
		t.Errorf("textarea breakout not escaped")
	}
	code, raw, h := get(t, srv, "/raw/runlevel-six/stormkeep/x/v1.md", "owner")
	if code != 200 || !strings.HasPrefix(h.Get("Content-Type"), "text/plain") || !strings.Contains(h.Get("Content-Disposition"), "attachment") || !strings.Contains(raw, "<script>alert(1)") {
		t.Errorf("raw %d %v", code, h)
	}
	if code, _, _ := get(t, srv, "/raw/runlevel-six/stormkeep/x/../../etc", "owner"); code == 200 {
		t.Error("raw traversal")
	}
}

func csrfFor(wb *web, user string, d *Draft, v int) string { return wb.csrf(user, d, v) }

func TestOpenPR(t *testing.T) {
	srv, wb, f := setupWeb(t)
	d, _, _ := wb.st.Save("runlevel-six/stormkeep", "almanac", "# Almanac\n", "", true)
	form := url.Values{"v": {"1"}, "csrf": {csrfFor(wb, "owner", d, 1)}}
	path := "/d/runlevel-six/stormkeep/almanac/pr"

	if code, _, _ := post(t, srv, path, "owner", "", form); code != 403 {
		t.Errorf("no origin: %d", code)
	}
	if code, _, _ := post(t, srv, path, "owner", "https://evil.example", form); code != 403 {
		t.Errorf("cross origin: %d", code)
	}
	bad := url.Values{"v": {"1"}, "csrf": {"nope"}}
	if code, _, _ := post(t, srv, path, "owner", "https://drafts.example.org", bad); code != 403 {
		t.Errorf("bad csrf: %d", code)
	}
	if code, _, _ := post(t, srv, path, "guest", "https://drafts.example.org", url.Values{"v": {"1"}, "csrf": {csrfFor(wb, "guest", d, 1)}}); code != 403 {
		t.Errorf("not the owner: %d", code)
	}
	if len(f.brokerReq) != 0 {
		t.Fatalf("broker called before the checks passed")
	}

	code, body, loc := post(t, srv, path, "owner", "https://drafts.example.org", form)
	if code != 303 || loc != "https://github.com/runlevel-six/stormkeep/pull/8" {
		t.Fatalf("open: %d %s %s", code, body, loc)
	}
	// The broker got a token for exactly this content, path and fork.
	c, err := designtoken.Verify([]byte(strings.Repeat("d", 32)), f.brokerReq[0]["token"], time.Now())
	if err != nil || c.Fork != "runlevel-six-builds/stormkeep" || c.Path != "docs/designs/almanac.md" || c.Branch != "familiar/design-almanac" {
		t.Fatalf("token %+v %v", c, err)
	}
	content, _ := base64.StdEncoding.DecodeString(f.brokerReq[0]["content_base64"])
	if string(content) != "# Almanac\n" || designtoken.Sum(content) != c.SHA256 {
		t.Errorf("content %q", content)
	}
	pr := f.created[0]
	if pr["head"] != "runlevel-six-builds:familiar/design-almanac" || pr["base"] != "master" || pr["maintainer_can_modify"] != false {
		t.Errorf("pr %v", pr)
	}
	if d2, _ := wb.st.Get("runlevel-six/stormkeep", "almanac"); d2.PR != "https://github.com/runlevel-six/stormkeep/pull/8" {
		t.Errorf("PR not recorded: %+v", d2)
	}

	// A new version: the stale page's form is refused, the fresh one updates
	// the existing PR instead of opening another.
	d, _, _ = wb.st.Save("runlevel-six/stormkeep", "almanac", "# Almanac v2\n", "", true)
	if code, _, _ := post(t, srv, path, "owner", "https://drafts.example.org", form); code != 403 && code != 409 {
		t.Errorf("stale version: %d", code)
	}
	code, _, loc = post(t, srv, path, "owner", "https://drafts.example.org", url.Values{"v": {"2"}, "csrf": {csrfFor(wb, "owner", d, 2)}})
	if code != 303 || loc != "https://github.com/runlevel-six/stormkeep/pull/7" || len(f.created) != 1 {
		t.Errorf("update: %d %s created=%d", code, loc, len(f.created))
	}
}

func TestOpenPRNeedsConfirmationAfterPrivateReads(t *testing.T) {
	srv, wb, f := setupWeb(t)
	f.readsJSON = `{"complete_since":"2026-12-05T20:00:00Z","reads":[{"repository":"example-owner/private-repo","last_read":"` + time.Now().UTC().Format(time.RFC3339) + `"}]}`
	d, _, _ := wb.st.Save("runlevel-six/stormkeep", "almanac", "# A\n", "", true)
	_, body, _ := get(t, srv, "/d/runlevel-six/stormkeep/almanac", "owner")
	if !strings.Contains(body, "example-owner/private-repo") || !strings.Contains(body, `name="confirm_private"`) {
		t.Fatalf("warning or checkbox missing")
	}
	form := url.Values{"v": {"1"}, "csrf": {csrfFor(wb, "owner", d, 1)}}
	if code, _, _ := post(t, srv, "/d/runlevel-six/stormkeep/almanac/pr", "owner", "https://drafts.example.org", form); code != 412 {
		t.Errorf("unconfirmed: %d", code)
	}
	form.Set("confirm_private", "yes")
	if code, _, _ := post(t, srv, "/d/runlevel-six/stormkeep/almanac/pr", "owner", "https://drafts.example.org", form); code != 303 {
		t.Errorf("confirmed: %d", code)
	}
	// repo-read unreachable counts as "may contain private material".
	f.readsJSON = "not json"
	d, _, _ = wb.st.Save("runlevel-six/stormkeep", "almanac", "# B\n", "", true)
	if code, _, _ := post(t, srv, "/d/runlevel-six/stormkeep/almanac/pr", "owner", "https://drafts.example.org",
		url.Values{"v": {"2"}, "csrf": {csrfFor(wb, "owner", d, 2)}}); code != 412 {
		t.Errorf("unknown reads: %d", code)
	}
}

func TestOpenPRRefusesPrivateAndUnroutedRepos(t *testing.T) {
	_, wb, f := setupWeb(t)
	d, _, _ := wb.st.Save("runlevel-six/stormkeep", "almanac", "# A\n", "", true)
	f.private = true
	if _, err := wb.pub.publish(context.Background(), d, d.Latest(), []byte("# A\n"), "owner"); err == nil || !strings.Contains(err.Error(), "private") {
		t.Errorf("private: %v", err)
	}
	d2, _, _ := wb.st.Save("runlevel-six/other", "x", "# A\n", "", true)
	if _, err := wb.pub.publish(context.Background(), d2, d2.Latest(), []byte("# A\n"), "owner"); err == nil {
		t.Error("unrouted repo published")
	}
	if len(f.brokerReq) != 0 {
		t.Error("broker called")
	}
}

// ---------- MCP ----------

func TestToolsSaveInPartsAndNoPublish(t *testing.T) {
	st := newStore(t)
	ts := tools(st, "https://drafts.example.org", newMetrics())
	for _, tool := range ts {
		if strings.Contains(strings.ToLower(tool.Name), "pr") || strings.Contains(strings.ToLower(tool.Name), "publish") || tool.Write {
			t.Errorf("tool %s can publish", tool.Name)
		}
	}
	save := ts[0].Handler
	out, err := save(context.Background(), json.RawMessage(`{"repository":"runlevel-six/stormkeep","name":"almanac","markdown":"part 1\n","final":false}`))
	if err != nil || out.(map[string]any)["held"] != true {
		t.Fatalf("%v %v", out, err)
	}
	out, err = save(context.Background(), json.RawMessage(`{"repository":"runlevel-six/stormkeep","name":"almanac","markdown":"part 2\n"}`))
	if err != nil {
		t.Fatal(err)
	}
	m := out.(map[string]any)
	if m["version"] != 1 || m["url"] != "https://drafts.example.org/d/runlevel-six/stormkeep/almanac" {
		t.Errorf("%v", m)
	}
	out, _ = ts[2].Handler(context.Background(), json.RawMessage(`{"repository":"runlevel-six/stormkeep","name":"almanac"}`))
	if out.(map[string]any)["markdown"] != "part 1\npart 2\n" {
		t.Errorf("read %v", out)
	}
}

func TestPageShowsPRStateAndDefaultBranch(t *testing.T) {
	srv, wb, f := setupWeb(t)
	d, _, _ := wb.st.Save("runlevel-six/stormkeep", "almanac", "# Almanac\n", "", true)
	_, body, _ := get(t, srv, "/d/runlevel-six/stormkeep/almanac", "owner")
	if !strings.Contains(body, "isn't on the default branch yet") || !strings.Contains(body, "Open PR on runlevel-six/stormkeep") {
		t.Errorf("new draft: %s", body)
	}
	_ = wb.st.SetPR(d, "https://github.com/runlevel-six/stormkeep/pull/10")
	f.upstreamDoc = "# Almanac\n"
	_, body, _ = get(t, srv, "/d/runlevel-six/stormkeep/almanac", "owner")
	if !strings.Contains(body, "(merged)") || !strings.Contains(body, "nothing to publish") || !strings.Contains(body, "Open a new PR") {
		t.Errorf("merged, same: %s", body)
	}
	f.upstreamDoc = "# Almanac, changed on master\n"
	_, body, _ = get(t, srv, "/d/runlevel-six/stormkeep/almanac", "owner")
	if !strings.Contains(body, "differs from") {
		t.Errorf("merged, different: %s", body)
	}
}

func TestDenylistMatching(t *testing.T) {
	f := t.TempDir() + "/denylist"
	_ = os.WriteFile(f, []byte("# site terms\nquux\nexample.org\n\nSecretHost\n"), 0o600)
	d := loadDenylist(f)
	if !d.configured || !d.ok || len(d.terms) != 3 {
		t.Fatalf("%+v", d)
	}
	got := d.hits("A quuxify design.\nUses Quux for media.\nSee docs.example.org/x and secrethost_v2.\nmy-example.org-thing is fine?")
	want := []denyHit{{"quux", 2}, {"example.org", 3}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("hits %v, want %v (whole words only, case-insensitive; secrethost_v2 is one word)", got, want)
	}
	if h := d.hits("Nothing here: quuxify, Quuxglass."); len(h) != 0 {
		t.Fatalf("substring matched: %v", h)
	}
	if u := loadDenylist(t.TempDir() + "/missing"); !u.configured || u.ok {
		t.Fatalf("unreadable list: %+v", u)
	}
	if n := loadDenylist(""); n.configured {
		t.Fatal("no file is not configured")
	}
}

// The public-doc gate: a denylisted term keeps a version from being
// published, the page says which and where, and an unreadable list refuses
// everything.
func TestOpenPRRefusesDenylisted(t *testing.T) {
	srv, wb, f := setupWeb(t)
	wb.deny = denylist{configured: true, ok: true, terms: []string{"zorbhost"}}
	d, _, _ := wb.st.Save("runlevel-six/stormkeep", "almanac", "# Almanac\n\nRuns on Zorbhost's Ceph.\n", "", true)
	_, body, _ := get(t, srv, "/d/runlevel-six/stormkeep/almanac", "owner")
	if !strings.Contains(body, "<code>zorbhost</code> on line 3") || strings.Contains(body, `id="pr-form"`) {
		t.Fatalf("page: hit not shown or Open PR still offered")
	}
	form := url.Values{"v": {"1"}, "csrf": {csrfFor(wb, "owner", d, 1)}}
	if code, msg, _ := post(t, srv, "/d/runlevel-six/stormkeep/almanac/pr", "owner", "https://drafts.example.org", form); code != 412 || !strings.Contains(msg, "denylisted") {
		t.Fatalf("Open PR with a hit: %d %s", code, msg)
	}
	if len(f.brokerReq) != 0 {
		t.Fatal("published despite a denylisted term")
	}
	// A clean version publishes.
	d, _, _ = wb.st.Save("runlevel-six/stormkeep", "almanac", "# Almanac\n\nNo site details.\n", "", true)
	_, body, _ = get(t, srv, "/d/runlevel-six/stormkeep/almanac", "owner")
	if !strings.Contains(body, "Denylist: clear") {
		t.Fatal("clear notice missing")
	}
	form = url.Values{"v": {"2"}, "csrf": {csrfFor(wb, "owner", d, 2)}}
	if code, msg, _ := post(t, srv, "/d/runlevel-six/stormkeep/almanac/pr", "owner", "https://drafts.example.org", form); code != 303 {
		t.Fatalf("clean version: %d %s", code, msg)
	}
	// Configured but unreadable: refused.
	wb.deny = denylist{configured: true}
	if code, _, _ := post(t, srv, "/d/runlevel-six/stormkeep/almanac/pr", "owner", "https://drafts.example.org", form); code != 412 {
		t.Fatalf("unreadable list: %d", code)
	}
}
