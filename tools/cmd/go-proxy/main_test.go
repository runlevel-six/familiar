// SPDX-License-Identifier: Apache-2.0

package main

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestProxy(t *testing.T) {
	var hits atomic.Int32
	storage := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ZIPDATA"))
	}))
	defer storage.Close()
	evil := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("EVIL")) }))
	defer evil.Close()
	su, _ := url.Parse(storage.URL)
	eu, _ := url.Parse(evil.URL)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/example.com/m/@v/v1.0.0.zip":
			http.Redirect(w, r, storage.URL+"/bucket/m.zip", http.StatusFound)
		case "/example.com/m/@v/v1.0.0.mod":
			_, _ = w.Write([]byte("module example.com/m\n"))
		case "/example.com/bad/@v/v1.0.0.zip":
			http.Redirect(w, r, evil.URL+"/x", http.StatusFound)
		case "/example.com/m/@v/list":
			_, _ = w.Write([]byte("v1.0.0\n"))
		case "/lookup/example.com/m@v1.0.0":
			_, _ = w.Write([]byte("sum"))
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer up.Close()
	c := storage.Client()
	p := &proxy{modURL: up.URL, sumURL: up.URL, redirectHosts: []string{su.Host}, http: &http.Client{Transport: c.Transport, Timeout: time.Minute},
		cacheDir: t.TempDir(), cacheMax: 1 << 20, maxBody: 1 << 20, log: slog.New(slog.NewTextHandler(io.Discard, nil)), metrics: newMetrics()}
	_ = eu
	get := func(method, path string) (int, string) {
		r := httptest.NewRequest(method, path, nil)
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	if c, b := get("GET", "/example.com/m/@v/v1.0.0.zip"); c != 200 || b != "ZIPDATA" {
		t.Fatalf("zip via redirect: %d %q", c, b)
	}
	before := hits.Load()
	if c, b := get("GET", "/example.com/m/@v/v1.0.0.zip"); c != 200 || b != "ZIPDATA" || hits.Load() != before {
		t.Fatalf("zip not served from cache: %d %q hits %d->%d", c, b, before, hits.Load())
	}
	if c, b := get("GET", "/example.com/m/@v/v1.0.0.mod"); c != 200 || !strings.Contains(b, "module") {
		t.Fatalf("mod: %d %q", c, b)
	}
	if c, _ := get("GET", "/example.com/bad/@v/v1.0.0.zip"); c != http.StatusBadGateway {
		t.Fatalf("redirect to another host followed: %d", c)
	}
	if c, b := get("GET", "/sumdb/sum.golang.org/lookup/example.com/m@v1.0.0"); c != 200 || b != "sum" {
		t.Fatalf("sumdb: %d %q", c, b)
	}
	if c, _ := get("GET", "/sumdb/sum.golang.org/supported"); c != 200 {
		t.Fatal("sumdb supported")
	}
	if c, _ := get("GET", "/sumdb/other.example/lookup/x"); c != 404 {
		t.Fatal("other checksum database proxied")
	}
	for _, p := range []string{"/sumdb/sum.golang.org.evil.example/lookup/x", "/sumdb/sum.golang.org@evil.example/lookup/x"} {
		if c, _ := get("GET", p); c != 404 {
			t.Fatalf("%s: another host proxied (%d)", p, c)
		}
	}
	if c, _ := get("POST", "/example.com/m/@v/list"); c != 405 {
		t.Fatal("POST accepted")
	}
	if c, _ := get("GET", "/example.com/nope/@v/v9.zip"); c != 404 {
		t.Fatal("404 not passed on")
	}
	for _, bad := range []string{"/../etc/passwd", "/a//b", "/a b"} {
		r := httptest.NewRequest("GET", "/", nil)
		r.URL.Path = bad
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		if w.Code != 404 {
			t.Errorf("%q: %d", bad, w.Code)
		}
	}
	// Eviction keeps the cache under its cap.
	p.cacheMax = 10
	if c, _ := get("GET", "/example.com/m/@v/v1.0.0.mod"); c != 200 {
		t.Fatal("mod after cap")
	}
}

func TestPackageEcosystems(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.EscapedPath()+" "+r.Header.Get("Accept"))
		mu.Unlock()
		switch r.URL.EscapedPath() {
		case "/npm-up/left-pad", "/npm-up/@types%2Fnode":
			_, _ = w.Write([]byte(`{"name":"x"}`))
		case "/npm-up/@types/node/-/node-26.0.0.tgz", "/npm-up/left-pad/-/left-pad-1.3.0.tgz":
			_, _ = w.Write([]byte("TARBALL"))
		case "/pypi-up/simple/requests/":
			_, _ = w.Write([]byte(`<a href="https://` + r.Host + `/files-up/packages/aa/bb/requests-2.32.0-py3-none-any.whl#sha256=00">requests</a>`))
		case "/pypi-up/simple/Requests/":
			http.Redirect(w, r, "/pypi-up/simple/requests/", http.StatusMovedPermanently)
		case "/files-up/packages/aa/bb/requests-2.32.0-py3-none-any.whl":
			_, _ = w.Write([]byte("WHEEL"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer up.Close()
	newP := func(on bool) *proxy {
		p := &proxy{modURL: up.URL, sumURL: up.URL, http: up.Client(), cacheDir: t.TempDir(), cacheMax: 1 << 20, maxBody: 1 << 20,
			log: slog.New(slog.NewTextHandler(io.Discard, nil)), metrics: newMetrics()}
		if on {
			p.npmURL, p.pypiURL, p.pypiFilesURL = up.URL+"/npm-up", up.URL+"/pypi-up", up.URL+"/files-up"
		}
		return p
	}
	get := func(p *proxy, path, accept string) (int, string) {
		r := httptest.NewRequest("GET", path, nil)
		if accept != "" {
			r.Header.Set("Accept", accept)
		}
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	off := newP(false)
	for _, path := range []string{"/npm/left-pad", "/pypi/simple/requests/"} {
		if c, _ := get(off, path, ""); c != 404 {
			t.Errorf("%s served while its ecosystem is off: %d", path, c)
		}
	}

	p := newP(true)
	const abbrev = "application/vnd.npm.install-v1+json"
	if c, b := get(p, "/npm/left-pad", abbrev); c != 200 || b != `{"name":"x"}` {
		t.Fatalf("npm metadata: %d %q", c, b)
	}
	if c, b := get(p, "/npm/@types%2Fnode", abbrev); c != 200 || b != `{"name":"x"}` {
		t.Fatalf("scoped npm metadata: %d %q", c, b)
	}
	mu.Lock()
	if !strings.Contains(strings.Join(seen, "\n"), "/npm-up/@types%2Fnode "+abbrev) {
		t.Errorf("scoped name or Accept not passed on as sent:\n%s", strings.Join(seen, "\n"))
	}
	mu.Unlock()
	for _, path := range []string{"/npm/@types/node/-/node-26.0.0.tgz", "/npm/left-pad/-/left-pad-1.3.0.tgz"} {
		if c, b := get(p, path, ""); c != 200 || b != "TARBALL" {
			t.Fatalf("%s: %d %q", path, c, b)
		}
		mu.Lock()
		n := len(seen)
		mu.Unlock()
		if c, b := get(p, path, ""); c != 200 || b != "TARBALL" {
			t.Fatalf("%s again: %d %q", path, c, b)
		}
		mu.Lock()
		if len(seen) != n {
			t.Errorf("%s not served from the cache", path)
		}
		mu.Unlock()
	}

	// PyPI: file links point back at this proxy, and files are cached.
	c, b := get(p, "/pypi/simple/requests/", "application/vnd.pypi.simple.v1+html")
	if c != 200 || !strings.Contains(b, `href="/pypi/files/packages/aa/bb/requests-2.32.0-py3-none-any.whl#sha256=00"`) || strings.Contains(b, "files-up") {
		t.Fatalf("pypi index: %d %q", c, b)
	}
	if c, b := get(p, "/pypi/simple/Requests/", ""); c != 200 || !strings.Contains(b, "/pypi/files/") {
		t.Fatalf("pypi index after PyPI's redirect: %d %q", c, b)
	}
	if c, b := get(p, "/pypi/files/packages/aa/bb/requests-2.32.0-py3-none-any.whl", ""); c != 200 || b != "WHEEL" {
		t.Fatalf("pypi file: %d %q", c, b)
	}

	for _, path := range []string{
		"/npm/-/v1/search?text=x",            // registry API, not a package
		"/npm/left-pad/1.3.0",                // a version document
		"/npm/../etc/passwd",                 //
		"/npm/@types/node",                   // scoped metadata must be escaped
		"/npm/left-pad/-/../../x.tgz",        //
		"/pypi/simple/",                      // the whole index
		"/pypi/pypi/requests/json",           // the JSON API
		"/pypi/files/packages/../../etc/x",   //
		"/pypi/files/other/aa/x.whl",         // not under packages/
		"/pypi/simple/requests/../../admin/", //
	} {
		if c, _ := get(p, path, ""); c != 404 {
			t.Errorf("%s: %d, want 404", path, c)
		}
	}
	r := httptest.NewRequest("POST", "/npm/-/npm/v1/security/advisories/bulk", strings.NewReader("{}"))
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("npm audit POST: %d", w.Code)
	}
}

// A strict listener (every build of non-public data): the mirror is never
// asked to fetch from an origin, and the checksum database is asked to look
// up only a version the mirror already has. Otherwise a module path chosen by
// a build would reach the host it names (the private-data leak this closes).
func TestStrictListener(t *testing.T) {
	var mu sync.Mutex
	var seen []string // upstream requests: path and whether no-fetch was asked
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.Path+" nofetch="+r.Header.Get("Disable-Module-Fetch"))
		mu.Unlock()
		switch r.URL.Path {
		case "/example.com/m/@v/v1.0.0.info":
			_, _ = w.Write([]byte(`{"Version":"v1.0.0"}`))
		case "/lookup/example.com/m@v1.0.0":
			_, _ = w.Write([]byte("sum"))
		case "/latest", "/tile/8/0/001":
			_, _ = w.Write([]byte("tree"))
		default:
			http.Error(w, "not found: temporarily unavailable", http.StatusNotFound)
		}
	}))
	defer up.Close()
	p := &proxy{modURL: up.URL, sumURL: up.URL, http: &http.Client{Timeout: time.Minute}, strict: true,
		cacheDir: t.TempDir(), cacheMax: 1 << 20, maxBody: 1 << 20, log: slog.New(slog.NewTextHandler(io.Discard, nil)), metrics: newMetrics()}
	get := func(path string) (int, string) {
		w := httptest.NewRecorder()
		p.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		return w.Code, w.Body.String()
	}
	reset := func() []string { mu.Lock(); defer mu.Unlock(); s := seen; seen = nil; return s }

	if c, b := get("/example.com/m/@v/v1.0.0.info"); c != 200 || !strings.Contains(b, "v1.0.0") {
		t.Fatalf("a module the mirror has: %d %q", c, b)
	}
	if c, _ := get("/attacker.example/c2VjcmV0/@v/list"); c != 404 {
		t.Fatalf("a module the mirror lacks: %d", c)
	}
	for _, s := range reset() {
		if !strings.HasSuffix(s, " nofetch=true") {
			t.Fatalf("the mirror was asked without Disable-Module-Fetch: %s", s)
		}
	}
	if c, b := get("/sumdb/sum.golang.org/lookup/example.com/m@v1.0.0"); c != 200 || b != "sum" {
		t.Fatalf("lookup of a version the mirror has: %d %q", c, b)
	}
	reset()
	for _, path := range []string{
		"/sumdb/sum.golang.org/lookup/attacker.example/c2VjcmV0@v1.0.0",
		"/sumdb/sum.golang.org/lookup/attacker.example/x@v1.0.0?x=y",
		"/sumdb/sum.golang.org/attacker.example/c2VjcmV0",
		"/sumdb/sum.golang.org/tile/8/0/c2VjcmV0",
	} {
		if c, _ := get(path); c != 404 {
			t.Fatalf("%s: passed on (%d)", path, c)
		}
	}
	for _, s := range reset() {
		if strings.HasPrefix(s, "/lookup/") || !strings.HasSuffix(s, " nofetch=true") {
			t.Fatalf("the checksum database was asked for a version the mirror lacks: %s", s)
		}
	}
	for _, path := range []string{"/sumdb/sum.golang.org/latest", "/sumdb/sum.golang.org/tile/8/0/001"} {
		if c, _ := get(path); c != 200 {
			t.Fatalf("%s: %d", path, c)
		}
	}

	// The open listener (public builds) is unchanged: the mirror may fetch.
	reset()
	open := *p
	open.strict = false
	w := httptest.NewRecorder()
	open.ServeHTTP(w, httptest.NewRequest("GET", "/sumdb/sum.golang.org/lookup/example.com/n@v1.0.0", nil))
	if got := reset(); len(got) != 1 || got[0] != "/lookup/example.com/n@v1.0.0 nofetch=" {
		t.Fatalf("open listener: %v", got)
	}
}
