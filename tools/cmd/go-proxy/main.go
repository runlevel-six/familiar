// SPDX-License-Identifier: Apache-2.0

// go-proxy is v3 builders' and verifiers' only route to Go modules (M3,
// ADR-0014; owner 2026-12-13): an in-cluster pass-through cache of the
// public module proxy, so sandboxes reach no internet host at all.
//
//   - GET only; module paths go to proxy.golang.org, /sumdb/sum.golang.org/…
//     to sum.golang.org (the go command checks every module against the
//     checksum database's signed tree itself, so this proxy can't substitute
//     content: it can only fail to serve it).
//   - Redirects are followed server-side, and only to storage.googleapis.com
//     (where the module proxy keeps its zips).
//   - Immutable answers (a version's .info, .mod and .zip) are cached on disk
//     under a size cap; lists, @latest and the checksum database aren't.
//   - No credentials: public data, reachable only from builder and verifier
//     pods (network policy).
//
// Two listeners, one cache. The strict one (LISTEN) is for every build: it
// asks the module mirror for modules it already has and never lets the mirror
// fetch one from its origin (the Disable-Module-Fetch header), and it passes
// a checksum-database lookup on only for a module version the mirror already
// has. A module path is data a build chooses: were the mirror to fetch it, the
// host it names would receive it, and a build of private code could send that
// code out piece by piece. The open listener (LISTEN_OPEN, optional) lets the
// mirror fetch, for builds of public data only (network policy, by a label the
// control plane sets).
//
// npm and PyPI (X-1, X-2; ADR-0019), each only when listed in ECOSYSTEMS:
//
//   - /npm/<package> (metadata, passed through) and /npm/<package>/-/<file>.tgz
//     (cached) from the npm registry. npm replaces registry.npmjs.org in
//     tarball URLs with its configured registry by default, and checks every
//     tarball against the lockfile's integrity hash, so this proxy can't
//     substitute content either.
//   - /pypi/simple/<project>/ from PyPI's simple index (passed through, with
//     file links rewritten to /pypi/files/...), and /pypi/files/packages/...
//     (cached) from its file host. pip checks each file against the hash the
//     index gives (and a hash-locked requirements file's, when there is one).
//   - Package paths can't collide with Go module paths: a module path's first
//     element always contains a dot.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/mcp"
	"github.com/runlevel-six/familiar/tools/internal/promtext"
)

var version = "dev"

type proxy struct {
	modURL, sumURL string // https://proxy.golang.org, https://sum.golang.org
	redirectHosts  []string
	// npm and PyPI (empty: that ecosystem is off).
	npmURL, pypiURL, pypiFilesURL string // https://registry.npmjs.org, https://pypi.org, https://files.pythonhosted.org
	http                          *http.Client
	cacheDir                      string
	cacheMax                      int64 // bytes
	maxBody                       int64
	log                           *slog.Logger
	metrics                       *promtext.Registry
	// strict: the mirror never fetches from an origin on this listener's
	// behalf (see the package comment).
	strict bool
}

// cacheMu guards eviction and renames in the one cache both listeners share.
var cacheMu sync.Mutex

var (
	// A version's immutable files: <module>/@v/<version>.{info,mod,zip}.
	immutableRe = regexp.MustCompile(`^/[^?#]+/@v/[^/]+\.(info|mod|zip)$`)
	pathRe      = regexp.MustCompile(`^/[A-Za-z0-9!._~/+@-]+$`)

	// npm: a package's metadata, or one of its tarballs. Scoped names come
	// with the slash escaped (@scope%2fname) for metadata, plain for tarballs.
	npmMetaRe    = regexp.MustCompile(`^/npm/(@[A-Za-z0-9._~-]+%2[fF])?[A-Za-z0-9._~-]+$`)
	npmTarballRe = regexp.MustCompile(`^/npm/(@[A-Za-z0-9._~-]+/)?[A-Za-z0-9._~-]+/-/[A-Za-z0-9._~@+-]+\.tgz$`)
	// PyPI: one project's simple index page, or one file.
	pypiIndexRe = regexp.MustCompile(`^/pypi/simple/[A-Za-z0-9._-]+/$`)
	pypiFileRe  = regexp.MustCompile(`^/pypi/files/packages/[A-Za-z0-9._/+!-]+$`)

	// The checksum database's requests a strict listener passes on: the
	// signed tree head, tiles (numbers only), and lookups of one module
	// version (checked against the mirror first).
	sumTileRe   = regexp.MustCompile(`^/tile/[0-9]{1,2}/([0-9]{1,2}|data)(/x[0-9]{3})*/[0-9]{3}(\.p/[0-9]{1,3})?$`)
	sumLookupRe = regexp.MustCompile(`^/lookup/([A-Za-z0-9!._~/+-]+)@([A-Za-z0-9!._~+-]+)$`)
)

// noFetch is the module mirror's request header for "serve only what you
// already have; don't fetch from the origin".
const noFetch = "Disable-Module-Fetch"

// maxRewrite bounds a passed-through body that is rewritten in memory (a
// PyPI project's index page; the largest are a few MiB).
const maxRewrite = 24 << 20

// route is where one request goes upstream, and how it's served.
type route struct {
	kind      string
	upstream  string
	noFetch   bool // ask the mirror not to fetch from an origin
	cacheable bool
	accept    string              // forwarded Accept header (metadata formats)
	redirects []string            // hosts a redirect may go to
	rewrite   func([]byte) []byte // for passed-through bodies (PyPI index links)
	ctype     string              // content type of a cached file
}

func newMetrics() *promtext.Registry {
	m := promtext.New()
	m.Counter("go_proxy_requests_total", "Module requests, by kind and outcome.")
	m.Counter("go_proxy_bytes_total", "Bytes served to builders and verifiers.")
	m.Zero("go_proxy_bytes_total")
	return m
}

func (p *proxy) client(hosts []string) *http.Client {
	c := *p.http
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > 3 {
			return errors.New("too many redirects")
		}
		for _, h := range hosts {
			if req.URL.Scheme == "https" && req.URL.Host == h { // the exact host (and port, if any)
				return nil
			}
		}
		return fmt.Errorf("redirect to %s refused", req.URL.Hostname())
	}
	return &c
}

// route maps a request to its upstream; ok false: refused, with why.
func (p *proxy) route(r *http.Request) (route, string, bool) {
	path := r.URL.Path
	switch {
	case strings.HasPrefix(path, "/npm/"):
		esc := r.URL.EscapedPath()
		if p.npmURL == "" {
			return route{kind: "npm"}, "npm is not enabled", false
		}
		switch {
		case strings.Contains(esc, ".."):
		case npmTarballRe.MatchString(esc):
			return route{kind: "npm-tarball", upstream: p.npmURL + strings.TrimPrefix(esc, "/npm"), cacheable: true, ctype: "application/octet-stream"}, "", true
		case npmMetaRe.MatchString(esc):
			return route{kind: "npm-meta", upstream: p.npmURL + strings.TrimPrefix(esc, "/npm"), accept: r.Header.Get("Accept")}, "", true
		}
		return route{kind: "npm"}, "not an npm package path", false
	case strings.HasPrefix(path, "/pypi/"):
		if p.pypiURL == "" {
			return route{kind: "pypi"}, "PyPI is not enabled", false
		}
		switch {
		case strings.Contains(path, ".."), strings.Contains(path, "//"):
		case pypiIndexRe.MatchString(path):
			from := []byte(p.pypiFilesURL + "/")
			pu, _ := url.Parse(p.pypiURL)
			return route{kind: "pypi-index", upstream: p.pypiURL + strings.TrimPrefix(path, "/pypi"), accept: r.Header.Get("Accept"),
				redirects: []string{pu.Host}, rewrite: func(b []byte) []byte { return bytes.ReplaceAll(b, from, []byte("/pypi/files/")) }}, "", true
		case pypiFileRe.MatchString(path):
			return route{kind: "pypi-file", upstream: p.pypiFilesURL + strings.TrimPrefix(path, "/pypi/files"), cacheable: true, ctype: "application/octet-stream"}, "", true
		}
		return route{kind: "pypi"}, "not a PyPI project or file path", false
	}
	if !pathRe.MatchString(path) || strings.Contains(path, "..") || strings.Contains(path, "//") {
		return route{kind: "module"}, "not a module path", false
	}
	// The host must end the segment: "/sumdb/sum.golang.org.evil.example/…" or
	// "…org@other.host/…" would otherwise name another upstream host.
	if rest, ok := strings.CutPrefix(path, "/sumdb/sum.golang.org"); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
		if p.strict {
			if why, ok := p.sumAllowed(r, rest); !ok {
				return route{kind: "sumdb"}, why, false
			}
		}
		return route{kind: "sumdb", upstream: p.sumURL + rest}, "", true
	}
	if strings.HasPrefix(path, "/sumdb/") {
		return route{kind: "sumdb"}, "only sum.golang.org", false
	}
	return route{kind: "module", upstream: p.modURL + path, redirects: p.redirectHosts, noFetch: p.strict,
		cacheable: immutableRe.MatchString(path) && r.URL.RawQuery == "", ctype: contentType(path)}, "", true
}

// sumAllowed: on a strict listener, a checksum-database request goes on only
// if it can't make the database fetch a module from its origin: the tree
// head, a tile, or a lookup of a version the mirror already has (the database
// gets a module from the mirror, which then needs no origin either).
func (p *proxy) sumAllowed(r *http.Request, rest string) (string, bool) {
	if r.URL.RawQuery != "" {
		return "no query on the checksum database", false
	}
	switch {
	case rest == "/latest", sumTileRe.MatchString(rest):
		return "", true
	}
	m := sumLookupRe.FindStringSubmatch(rest)
	if m == nil || strings.Contains(m[1], "..") || strings.Contains(m[1], "//") || strings.HasPrefix(m[1], "/") {
		return "not a checksum-database request this proxy passes on", false
	}
	if p.mirrorHas(r, "/"+m[1]+"/@v/"+m[2]) {
		return "", true
	}
	return "the module mirror doesn't have " + m[1] + "@" + m[2] + "; a build on this listener can't make it fetch one", false
}

// mirrorHas: the cache or the mirror (without fetching) has this version.
func (p *proxy) mirrorHas(r *http.Request, base string) bool {
	for _, ext := range []string{".info", ".mod", ".zip"} {
		if _, err := os.Stat(p.cachePath(base + ext)); err == nil {
			return true
		}
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, p.modURL+base+".info", nil)
	if err != nil {
		return false
	}
	req.Header.Set("User-Agent", "familiar-go-proxy/"+version)
	req.Header.Set(noFetch, "true")
	resp, err := p.client(nil).Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	return resp.StatusCode == http.StatusOK
}

func (p *proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	kind, outcome := "module", "error"
	mode := "open"
	if p.strict {
		mode = "strict"
	}
	defer func() { p.metrics.Inc("go_proxy_requests_total", "kind", kind, "outcome", outcome, "listener", mode) }()
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		outcome = "refused"
		return
	}
	if r.URL.Path == "/sumdb/sum.golang.org/supported" {
		kind, outcome = "sumdb", "ok"
		w.WriteHeader(http.StatusOK) // the go command then asks us for the checksum database
		return
	}
	rt, why, ok := p.route(r)
	kind = rt.kind
	if !ok {
		http.Error(w, why, http.StatusNotFound)
		outcome = "refused"
		return
	}
	upstream, cacheable := rt.upstream, rt.cacheable && r.URL.RawQuery == ""
	path := r.URL.EscapedPath()
	if cacheable {
		if f, err := os.Open(p.cachePath(path)); err == nil {
			defer f.Close()
			st, _ := f.Stat()
			w.Header().Set("Content-Type", rt.ctype)
			w.Header().Set("Content-Length", strconv.FormatInt(st.Size(), 10))
			n, _ := io.Copy(w, f)
			p.metrics.Add("go_proxy_bytes_total", float64(n))
			outcome = "cached"
			return
		}
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, upstream, nil)
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	req.Header.Set("User-Agent", "familiar-go-proxy/"+version)
	if rt.noFetch {
		req.Header.Set(noFetch, "true")
	}
	if rt.accept != "" {
		req.Header.Set("Accept", rt.accept)
	}
	resp, err := p.client(rt.redirects).Do(req)
	if err != nil {
		p.log.Warn("upstream", "path", path, "err", err.Error())
		http.Error(w, "upstream unavailable", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// 404/410 are normal answers ("no such version"): pass them on.
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, io.LimitReader(resp.Body, 64<<10))
		outcome = strconv.Itoa(resp.StatusCode)
		return
	}
	if resp.ContentLength > p.maxBody {
		http.Error(w, "too large", http.StatusBadGateway)
		outcome = "too_large"
		return
	}
	body := io.LimitReader(resp.Body, p.maxBody+1)
	if rt.rewrite != nil {
		// Held in memory to rewrite: its own, smaller cap (the pod's memory
		// limit is far below maxBody).
		raw, err := io.ReadAll(io.LimitReader(resp.Body, maxRewrite+1))
		if err != nil || int64(len(raw)) > maxRewrite {
			http.Error(w, "index page too large or unreadable", http.StatusBadGateway)
			outcome = "too_large"
			return
		}
		raw = rt.rewrite(raw)
		w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
		n, _ := w.Write(raw)
		p.metrics.Add("go_proxy_bytes_total", float64(n))
		outcome = "ok"
		return
	}
	if !cacheable {
		w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
		n, _ := io.Copy(w, body)
		p.metrics.Add("go_proxy_bytes_total", float64(n))
		outcome = "ok"
		return
	}
	// Fetch whole into the cache, then serve from it: a truncated download
	// is never cached or served as complete.
	tmp, err := os.CreateTemp(p.cacheDir, "dl-*")
	if err != nil {
		http.Error(w, "cache", http.StatusInternalServerError)
		return
	}
	defer os.Remove(tmp.Name())
	n, err := io.Copy(tmp, body)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil || n > p.maxBody {
		http.Error(w, "upstream read failed", http.StatusBadGateway)
		return
	}
	dst := p.cachePath(path)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err == nil {
		cacheMu.Lock()
		p.evict(n)
		_ = os.Rename(tmp.Name(), dst)
		cacheMu.Unlock()
	}
	f, err := os.Open(dst)
	if err != nil {
		http.Error(w, "cache", http.StatusInternalServerError)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", rt.ctype)
	w.Header().Set("Content-Length", strconv.FormatInt(n, 10))
	m, _ := io.Copy(w, f)
	p.metrics.Add("go_proxy_bytes_total", float64(m))
	outcome = "fetched"
}

// cachePath: a hash, so no module path ever becomes a file path.
func (p *proxy) cachePath(path string) string {
	sum := sha256.Sum256([]byte(path))
	h := hex.EncodeToString(sum[:])
	return filepath.Join(p.cacheDir, "c", h[:2], h)
}

// evict removes the oldest cached files until n more bytes fit.
func (p *proxy) evict(n int64) {
	type ent struct {
		path string
		size int64
		mod  time.Time
	}
	var ents []ent
	var total int64
	_ = filepath.Walk(filepath.Join(p.cacheDir, "c"), func(path string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			ents = append(ents, ent{path, fi.Size(), fi.ModTime()})
			total += fi.Size()
		}
		return nil
	})
	for total+n > p.cacheMax && len(ents) > 0 {
		oldest := 0
		for i := range ents {
			if ents[i].mod.Before(ents[oldest].mod) {
				oldest = i
			}
		}
		_ = os.Remove(ents[oldest].path)
		total -= ents[oldest].size
		ents = append(ents[:oldest], ents[oldest+1:]...)
	}
}

func contentType(path string) string {
	switch {
	case strings.HasSuffix(path, ".zip"):
		return "application/zip"
	case strings.HasSuffix(path, ".info"):
		return "application/json"
	}
	return "text/plain; charset=utf-8"
}

func main() {
	log := mcp.NewLogger()
	maxMiB, _ := strconv.ParseInt(mcp.Env("CACHE_MAX_MIB", "2048"), 10, 64)
	bodyMiB, _ := strconv.ParseInt(mcp.Env("MAX_BODY_MIB", "256"), 10, 64)
	modURL, _ := url.Parse(mcp.Env("UPSTREAM_PROXY", "https://proxy.golang.org"))
	p := &proxy{
		modURL: strings.TrimRight(modURL.String(), "/"), sumURL: strings.TrimRight(mcp.Env("UPSTREAM_SUMDB", "https://sum.golang.org"), "/"),
		redirectHosts: strings.Split(mcp.Env("REDIRECT_HOSTS", "storage.googleapis.com"), ","),
		http:          &http.Client{Timeout: 5 * time.Minute},
		cacheDir:      mcp.Env("CACHE_DIR", "/cache"), cacheMax: maxMiB << 20, maxBody: bodyMiB << 20,
		log: log, metrics: newMetrics(),
	}
	for _, e := range strings.Split(mcp.Env("ECOSYSTEMS", "go"), ",") {
		switch strings.TrimSpace(e) {
		case "go", "":
		case "npm":
			p.npmURL = strings.TrimRight(mcp.Env("UPSTREAM_NPM", "https://registry.npmjs.org"), "/")
		case "pypi":
			p.pypiURL = strings.TrimRight(mcp.Env("UPSTREAM_PYPI", "https://pypi.org"), "/")
			p.pypiFilesURL = strings.TrimRight(mcp.Env("UPSTREAM_PYPI_FILES", "https://files.pythonhosted.org"), "/")
		default:
			log.Error("fatal", "err", "ECOSYSTEMS: go, npm, pypi")
			os.Exit(1)
		}
	}
	if err := os.MkdirAll(filepath.Join(p.cacheDir, "c"), 0o755); err != nil {
		log.Error("fatal", "err", err.Error())
		os.Exit(1)
	}
	serve := func(addr string, h *proxy) {
		mux := http.NewServeMux()
		mux.Handle("/metrics", p.metrics.Handler())
		mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
		mux.Handle("/", h)
		log.Info("listening", "addr", addr, "strict", h.strict, "version", version, "upstream", p.modURL)
		srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
		err := srv.ListenAndServe()
		log.Error("fatal", "addr", addr, "err", err.Error())
		os.Exit(1)
	}
	open := *p // the same cache, client and metrics; only strict differs
	p.strict = true
	if addr := mcp.Env("LISTEN_OPEN", ""); addr != "" {
		go serve(addr, &open)
	}
	serve(mcp.Env("LISTEN", ":8090"), p)
}
