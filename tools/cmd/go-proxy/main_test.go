// SPDX-License-Identifier: Apache-2.0

package main

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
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
