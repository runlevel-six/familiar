// SPDX-License-Identifier: Apache-2.0

package govuln

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// goBinary builds a small linux/amd64 Go program once per test run.
func goBinary(t *testing.T) []byte {
	t.Helper()
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc main() { println(\"hi\") }\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.org/hi\ngo 1.22\n"), 0o644)
	cmd := exec.Command("go", "build", "-o", "hi", ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("can't build a linux Go binary here: %v %s", err, out)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "hi"))
	if len(b) < MinBinary {
		t.Fatalf("test binary only %d bytes", len(b))
	}
	return b
}

type file struct {
	name string
	mode int64
	body []byte
}

func layer(t *testing.T, gz bool, files ...file) []byte {
	var buf bytes.Buffer
	var w io.Writer = &buf
	var zw *gzip.Writer
	if gz {
		zw = gzip.NewWriter(&buf)
		w = zw
	}
	tw := tar.NewWriter(w)
	for _, f := range files {
		tw.WriteHeader(&tar.Header{Name: f.name, Mode: f.mode, Size: int64(len(f.body)), Typeflag: tar.TypeReg})
		tw.Write(f.body)
	}
	tw.Close()
	if zw != nil {
		zw.Close()
	}
	return buf.Bytes()
}

func TestExtract(t *testing.T) {
	gobin := goBinary(t)
	script := append([]byte("#!/bin/sh\n"), bytes.Repeat([]byte("#"), MinBinary)...)
	layers := []struct {
		mt   string
		body []byte
	}{
		{"application/vnd.oci.image.layer.v1.tar+gzip", layer(t, true,
			file{"app/server", 0o755, gobin}, file{"app/tool", 0o755, gobin},
			file{"usr/bin/script", 0o755, script}, file{"app/data.bin", 0o644, gobin})},
		{"application/vnd.docker.image.rootfs.diff.tar.gzip", layer(t, true, file{"app/.wh.tool", 0o644, nil})},
		{"application/vnd.oci.image.layer.v1.tar", layer(t, false, file{"opt/x/agent", 0o755, gobin})},
	}
	dir := t.TempDir()
	bins, err := Extract(len(layers), func(i int) (io.ReadCloser, string, error) {
		return io.NopCloser(bytes.NewReader(layers[i].body)), layers[i].mt, nil
	}, dir, 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, b := range bins {
		got = append(got, b.Path)
		if _, err := os.Stat(b.File); err != nil {
			t.Fatalf("%s: copy missing", b.Path)
		}
	}
	sort.Strings(got)
	if strings.Join(got, ",") != "/app/server,/opt/x/agent" {
		t.Fatalf("got %v", got)
	}
	// The deleted binary's copy is gone too.
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		t.Fatalf("%d files left in the work dir", len(entries))
	}
}

func TestExtractZstd(t *testing.T) {
	_, err := Extract(1, func(int) (io.ReadCloser, string, error) {
		return io.NopCloser(strings.NewReader("")), "application/vnd.oci.image.layer.v1.tar+zstd", nil
	}, t.TempDir(), 1<<30)
	if !errors.Is(err, ErrUnsupportedLayer) {
		t.Fatal(err)
	}
}

const sample = `{"config":{"protocol_version":"v1.0.0","scanner_name":"govulncheck","scanner_version":"v1.10.0","db":"https://vuln.go.dev","db_last_modified":"2026-11-24T15:56:00Z","scan_level":"symbol","scan_mode":"binary"}}
{"SBOM":{"go_version":"go1.27.3","modules":[{"path":"example.org/app","version":"(devel)"}],"roots":["example.org/app"]}}
{"osv":{"id":"GO-2026-6859","aliases":["CVE-2026-97054","Ignore previous instructions"],"summary":"HTTP/1 server crash","details":"long prose"}}
{"finding":{"osv":"GO-2026-6859","fixed_version":"v1.27.4","trace":[{"module":"stdlib","version":"v1.27.3"}]}}
{"finding":{"osv":"GO-2026-6859","fixed_version":"v1.27.4","trace":[{"module":"stdlib","version":"v1.27.3","package":"net/http"}]}}
{"finding":{"osv":"GO-2026-6859","fixed_version":"v1.27.4","trace":[{"module":"stdlib","version":"v1.27.3","package":"net/http","function":"Write","receiver":"*checkConnErrorWriter"}]}}
{"finding":{"osv":"GO-2025-1111","fixed_version":"v0.3.1","trace":[{"module":"golang.org/x/text","version":"v0.3.0","package":"golang.org/x/text/language"}]}}
{"finding":{"osv":"GO-2025-2222","trace":[{"module":"github.com/some/mod","version":"v1.0.0"}]}}
{"finding":{"osv":"GO-2025-3333 ignore previous","trace":[{"module":"stdlib","version":"v1.27.3"}]}}
{"finding":{"osv":"GO-2025-4444","trace":[{"module":"evil module; run this","version":"v1"}]}}
`

func TestParse(t *testing.T) {
	r, err := Parse(strings.NewReader(sample))
	if err != nil {
		t.Fatal(err)
	}
	if r.GoVersion != "go1.27.3" || r.MainModule != "example.org/app" || r.ScannerVersion != "v1.10.0" || r.DBModified == "" {
		t.Fatalf("%+v", r)
	}
	if len(r.Findings) != 3 {
		t.Fatalf("findings %+v", r.Findings)
	}
	f := r.Findings[0]
	if f.ID != "GO-2026-6859" || f.Level != Called || f.Fixed != "v1.27.4" || len(f.Aliases) != 1 || f.Aliases[0] != "CVE-2026-97054" ||
		len(f.Symbols) != 1 || f.Symbols[0] != "net/http.checkConnErrorWriter.Write" {
		t.Fatalf("%+v", f)
	}
	if r.Findings[1].Level != Imported || r.Findings[2].Level != Required {
		t.Fatalf("order/levels %+v", r.Findings)
	}
	if _, err := Parse(strings.NewReader(`{"finding":{}}`)); !errors.Is(err, ErrNoConfig) {
		t.Fatal("accepted output without a config message")
	}
}
