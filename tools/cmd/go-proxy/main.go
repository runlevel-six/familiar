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
package main

import (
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
	http           *http.Client
	cacheDir       string
	cacheMax       int64 // bytes
	maxBody        int64
	log            *slog.Logger
	metrics        *promtext.Registry
	mu             sync.Mutex
}

var (
	// A version's immutable files: <module>/@v/<version>.{info,mod,zip}.
	immutableRe = regexp.MustCompile(`^/[^?#]+/@v/[^/]+\.(info|mod|zip)$`)
	pathRe      = regexp.MustCompile(`^/[A-Za-z0-9!._~/+@-]+$`)
)

func newMetrics() *promtext.Registry {
	m := promtext.New()
	m.Counter("go_proxy_requests_total", "Module requests, by kind and outcome.")
	m.Counter("go_proxy_bytes_total", "Bytes served to builders and verifiers.")
	m.Zero("go_proxy_bytes_total")
	return m
}

func (p *proxy) client() *http.Client {
	c := *p.http
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > 3 {
			return errors.New("too many redirects")
		}
		for _, h := range p.redirectHosts {
			if req.URL.Scheme == "https" && req.URL.Host == h { // the exact host (and port, if any)
				return nil
			}
		}
		return fmt.Errorf("redirect to %s refused", req.URL.Hostname())
	}
	return &c
}

func (p *proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	kind, outcome := "module", "error"
	defer func() { p.metrics.Inc("go_proxy_requests_total", "kind", kind, "outcome", outcome) }()
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		outcome = "refused"
		return
	}
	path := r.URL.Path
	if !pathRe.MatchString(path) || strings.Contains(path, "..") || strings.Contains(path, "//") {
		http.Error(w, "not a module path", http.StatusNotFound)
		outcome = "refused"
		return
	}
	upstream := p.modURL + path
	if rest, ok := strings.CutPrefix(path, "/sumdb/sum.golang.org"); ok {
		kind = "sumdb"
		if rest == "/supported" {
			w.WriteHeader(http.StatusOK) // the go command then asks us for the checksum database
			outcome = "ok"
			return
		}
		upstream = p.sumURL + rest
	} else if strings.HasPrefix(path, "/sumdb/") {
		http.Error(w, "only sum.golang.org", http.StatusNotFound)
		outcome = "refused"
		return
	}
	cacheable := kind == "module" && immutableRe.MatchString(path) && r.URL.RawQuery == ""
	if cacheable {
		if f, err := os.Open(p.cachePath(path)); err == nil {
			defer f.Close()
			st, _ := f.Stat()
			w.Header().Set("Content-Type", contentType(path))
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
	resp, err := p.client().Do(req)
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
		p.mu.Lock()
		p.evict(n)
		_ = os.Rename(tmp.Name(), dst)
		p.mu.Unlock()
	}
	f, err := os.Open(dst)
	if err != nil {
		http.Error(w, "cache", http.StatusInternalServerError)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", contentType(path))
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
	if err := os.MkdirAll(filepath.Join(p.cacheDir, "c"), 0o755); err != nil {
		log.Error("fatal", "err", err.Error())
		os.Exit(1)
	}
	mux := http.NewServeMux()
	mux.Handle("/metrics", p.metrics.Handler())
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.Handle("/", p)
	addr := mcp.Env("LISTEN", ":8090")
	log.Info("listening", "addr", addr, "version", version, "upstream", p.modURL)
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	if err := srv.ListenAndServe(); err != nil {
		log.Error("fatal", "err", err.Error())
		os.Exit(1)
	}
}
