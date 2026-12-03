// SPDX-License-Identifier: Apache-2.0

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/runlevel-six/familiar/tools/internal/govuln"
	"github.com/runlevel-six/familiar/tools/internal/kube"
	"github.com/runlevel-six/familiar/tools/internal/registry"
)

func sum(b []byte) string { s := sha256.Sum256(b); return "sha256:" + hex.EncodeToString(s[:]) }

func linuxGoBinary(t *testing.T) []byte {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc main() { println(\"hi\") }\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.org/hi\ngo 1.22\n"), 0o644)
	cmd := exec.Command("go", "build", "-o", "hi", ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("can't build a linux Go binary: %v %s", err, out)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "hi"))
	return b
}

func gzLayer(name string, body []byte) []byte {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg})
	tw.Write(body)
	tw.Close()
	zw.Close()
	return buf.Bytes()
}

// world fakes the API server (pods, the ConfigMap) and a registry with two
// images: one with a Go binary, one with a shell script.
type world struct {
	api, reg     *httptest.Server
	cm           map[string]string
	pods         []map[string]any
	blobs        map[string][]byte
	manifests    map[string][]byte
	layerFetches atomic.Int32
}

func newWorld(t *testing.T) (*world, string, string) {
	w := &world{cm: map[string]string{}, blobs: map[string][]byte{}, manifests: map[string][]byte{}}
	addImage := func(layer []byte) string {
		w.blobs[sum(layer)] = layer
		m, _ := json.Marshal(map[string]any{"layers": []any{map[string]any{"mediaType": "application/vnd.oci.image.layer.v1.tar+gzip", "digest": sum(layer)}}})
		w.manifests[sum(m)] = m
		return sum(m)
	}
	goImg := addImage(gzLayer("usr/local/bin/app", linuxGoBinary(t)))
	shImg := addImage(gzLayer("usr/bin/run", append([]byte("#!/bin/sh\n"), bytes.Repeat([]byte("#"), govuln.MinBinary)...)))
	w.reg = httptest.NewTLSServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		d := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		switch {
		case strings.Contains(r.URL.Path, "/manifests/") && w.manifests[d] != nil:
			rw.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			rw.Write(w.manifests[d])
		case strings.Contains(r.URL.Path, "/blobs/") && w.blobs[d] != nil:
			w.layerFetches.Add(1)
			rw.Write(w.blobs[d])
		default:
			http.NotFound(rw, r)
		}
	}))
	t.Cleanup(w.reg.Close)
	host := strings.TrimPrefix(w.reg.URL, "https://")
	pod := func(image, id string) map[string]any {
		return map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "c", "image": image}}},
			"status": map[string]any{"phase": "Running", "containerStatuses": []any{map[string]any{"name": "c", "imageID": id}}}}
	}
	w.pods = []map[string]any{
		pod(host+"/team/app:v1", host+"/team/app@"+goImg),
		pod(host+"/team/app@"+goImg, host+"/team/app@"+goImg), // same digest, another reference
		pod(host+"/team/sh:v1", host+"/team/sh@"+shImg),
		pod("oci.example.org/x:1", "oci.example.org/x@sha256:"+strings.Repeat("e", 64)),
		pod("weird", "not-an-image-id"),
	}
	w.api = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/pods":
			json.NewEncoder(rw).Encode(map[string]any{"items": w.pods})
		case r.URL.Path == "/api/v1/namespaces/trivy-system/configmaps/govuln" && r.Method == http.MethodPatch:
			var p struct{ Data map[string]string }
			json.NewDecoder(r.Body).Decode(&p)
			for k, v := range p.Data {
				w.cm[k] = v
			}
			rw.Write([]byte("{}"))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			http.NotFound(rw, r)
		}
	}))
	t.Cleanup(w.api.Close)
	return w, host, goImg
}

const scanJSON = `{"config":{"scanner_version":"v1.10.0","db":"https://vuln.go.dev","db_last_modified":"2026-11-24T15:56:00Z"}}
{"SBOM":{"go_version":"go1.27.3","roots":["example.org/hi"]}}
{"osv":{"id":"GO-2026-6859","aliases":["CVE-2026-97054"]}}
{"finding":{"osv":"GO-2026-6859","fixed_version":"v1.27.4","trace":[{"module":"stdlib","version":"v1.27.3","package":"net/http","function":"Write","receiver":"*checkConnErrorWriter"}]}}
`

func fakeRunner(extracts *int) runner {
	return runner{
		extract: func(_ context.Context, bin string, out io.Writer) error {
			*extracts++
			_, err := io.WriteString(out, "extract of "+filepath.Base(bin))
			return err
		},
		scan: func(_ context.Context, ex string, out io.Writer) error {
			b, err := os.ReadFile(ex)
			if err != nil || !strings.HasPrefix(string(b), "extract of ") {
				return io.ErrUnexpectedEOF
			}
			_, err = io.WriteString(out, scanJSON)
			return err
		},
	}
}

func TestProcess(t *testing.T) {
	w, host, goImg := newWorld(t)
	k, _ := kube.DevProxy(w.api.URL)
	cfg := config{cache: t.TempDir(), work: t.TempDir(), namespace: "trivy-system", configMap: "govuln",
		allowed: map[string]bool{host: true}, maxBinary: 1 << 30, maxNew: 10, keepDays: 14}
	reg := &registry.Client{HTTP: w.reg.Client(), Allowed: cfg.allowed}
	extracts := 0
	log := slog.New(slog.DiscardHandler)
	if err := process(t.Context(), log, cfg, k, reg, fakeRunner(&extracts)); err != nil {
		t.Fatal(err)
	}
	var out govuln.Output
	if err := json.Unmarshal([]byte(w.cm[govuln.ConfigMapKey]), &out); err != nil {
		t.Fatal(err)
	}
	status := map[string]govuln.ImageResult{}
	for _, ir := range out.Images {
		status[strings.Join(ir.Images, ",")] = ir
	}
	g := status[host+"/team/app:v1,"+host+"/team/app@"+goImg]
	if g.Status != "ok" || g.Digest != goImg || len(g.Binaries) != 1 || g.Binaries[0].Path != "/usr/local/bin/app" ||
		len(g.Binaries[0].Findings) != 1 || g.Binaries[0].Findings[0].Level != govuln.Called {
		t.Fatalf("go image %+v", g)
	}
	if s := status[host+"/team/sh:v1"]; s.Status != "no_go" {
		t.Fatalf("shell image %+v", s)
	}
	if s := status["oci.example.org/x:1"]; s.Status != "registry_not_allowed" {
		t.Fatalf("other registry %+v", s)
	}
	if s := status["weird"]; s.Status != "image_id_unparsed" {
		t.Fatalf("bad image ID %+v", s)
	}
	if out.ScannerVersion != "v1.10.0" || extracts != 1 {
		t.Fatalf("scanner %q, %d extracts", out.ScannerVersion, extracts)
	}

	// prune leaves directories that aren't digests (lost+found) alone.
	os.MkdirAll(filepath.Join(cfg.cache, "lost+found"), 0o700)
	// The second run uses the cache: no pulls, no extracts, same results.
	fetches := w.layerFetches.Load()
	if err := process(t.Context(), log, cfg, k, reg, fakeRunner(&extracts)); err != nil {
		t.Fatal(err)
	}
	if w.layerFetches.Load() != fetches || extracts != 1 {
		t.Fatalf("second run pulled again: %d fetches, %d extracts", w.layerFetches.Load()-fetches, extracts)
	}
	if !strings.Contains(w.cm[govuln.ConfigMapKey], "GO-2026-6859") {
		t.Fatal("second run lost the findings")
	}
	if _, err := os.Stat(filepath.Join(cfg.cache, "lost+found")); err != nil {
		t.Fatal("prune deleted lost+found")
	}
}

func TestFit(t *testing.T) {
	f := govuln.Finding{ID: "GO-2026-0001", Module: "stdlib", Found: "v1.0.0", Level: govuln.Required}
	c := govuln.Finding{ID: "GO-2026-0002", Module: "stdlib", Found: "v1.0.0", Level: govuln.Called, Symbols: []string{strings.Repeat("x", 150)}}
	out := govuln.Output{}
	for i := 0; i < 2000; i++ {
		out.Images = append(out.Images, govuln.ImageResult{Digest: "d", Binaries: []govuln.BinaryResult{{Path: "/b", Result: govuln.Result{Findings: []govuln.Finding{f, f, c}}}}})
	}
	b, err := fit(&out)
	if err != nil || len(b) > maxConfigMap || out.Truncated == "" {
		t.Fatalf("%d bytes, truncated %q, %v", len(b), out.Truncated, err)
	}
	if !strings.Contains(string(b), "GO-2026-0002") {
		t.Fatal("dropped a called finding")
	}
}
