// SPDX-License-Identifier: Apache-2.0

// govuln: a nightly CronJob, beside the vulnerability scanner and outside
// familiar, that checks every Go binary in the running images with
// govulncheck (design §6.1, D27 step 3). The scanner doesn't analyse compiled
// binaries, so this is the cluster's only check of Go modules, and the only
// one that says whether a vulnerable function is actually called.
//
// For each running image digest not seen before, it pulls the layers from the
// registry (standard library client, digests checked), copies out the Go
// binaries, and keeps govulncheck's compact extract of each (-mode=extract)
// on its volume; the binaries are then deleted. Every run scans all extracts
// against the Go vulnerability database (which changes daily even when the
// images don't) and writes structured results, IDs, module paths, versions,
// reachability and Go symbols, each pattern-checked, to one ConfigMap that
// vuln-read reads. No advisory text is kept.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/govuln"
	"github.com/runlevel-six/familiar/tools/internal/kube"
	"github.com/runlevel-six/familiar/tools/internal/registry"
)

var version = "dev"

// ConfigMapKey holds the results in the ConfigMap.
const ConfigMapKey = "govuln.json"

// maxConfigMap leaves room under the API server's 1 MiB object limit.
const maxConfigMap = 900 << 10

type config struct {
	govulncheck string
	db          string
	cache, work string
	namespace   string
	configMap   string
	allowed     map[string]bool
	dockerCfg   string
	maxBinary   int64
	maxNew      int
	keepDays    int
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func loadConfig() (config, error) {
	c := config{
		govulncheck: env("GOVULNCHECK", "/govulncheck"),
		db:          env("VULN_DB", "https://vuln.go.dev"),
		cache:       env("CACHE_DIR", "/cache"),
		work:        env("WORK_DIR", "/work"),
		namespace:   os.Getenv("CONFIGMAP_NAMESPACE"),
		configMap:   env("CONFIGMAP", "govuln"),
		dockerCfg:   env("DOCKER_CONFIG_FILE", "/etc/govuln/pull/.dockerconfigjson"),
		allowed:     map[string]bool{},
	}
	for _, r := range strings.Split(env("REGISTRIES", "ghcr.io,registry-1.docker.io,quay.io,registry.k8s.io,k8s.gcr.io,mirror.gcr.io"), ",") {
		if r = strings.TrimSpace(r); r != "" {
			c.allowed[r] = true
		}
	}
	var err error
	if c.maxBinary, err = strconv.ParseInt(env("MAX_BINARY_MB", "512"), 10, 64); err != nil || c.maxBinary < 1 {
		return c, errors.New("MAX_BINARY_MB must be a positive integer")
	}
	c.maxBinary <<= 20
	if c.maxNew, err = strconv.Atoi(env("MAX_NEW_IMAGES", "100")); err != nil || c.maxNew < 0 {
		return c, errors.New("MAX_NEW_IMAGES must be a non-negative integer")
	}
	if c.keepDays, err = strconv.Atoi(env("KEEP_DAYS", "14")); err != nil || c.keepDays < 1 {
		return c, errors.New("KEEP_DAYS must be a positive integer")
	}
	if c.namespace == "" {
		return c, errors.New("CONFIGMAP_NAMESPACE is required")
	}
	return c, nil
}

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(log); err != nil {
		log.Error("run failed", "error", err.Error())
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	k, err := kube.InCluster()
	if err != nil {
		return err
	}
	creds := map[string]registry.Basic{}
	if b, err := os.ReadFile(cfg.dockerCfg); err == nil {
		if creds, err = registry.ParseDockerConfig(b); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	reg := &registry.Client{HTTP: &http.Client{Timeout: 30 * time.Minute}, Creds: creds, Allowed: cfg.allowed}
	ctx := context.Background()
	return process(ctx, log, cfg, k, reg, govulncheckRunner(cfg))
}

// runner runs govulncheck; a field so tests can fake it.
type runner struct {
	extract func(ctx context.Context, binary string, out io.Writer) error
	scan    func(ctx context.Context, extract string, out io.Writer) error
}

func govulncheckRunner(cfg config) runner {
	run := func(ctx context.Context, out io.Writer, args ...string) error {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, cfg.govulncheck, args...)
		cmd.Stdout = out
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		cmd.Env = []string{"HOME=" + cfg.work, "GOFLAGS=", "GOTOOLCHAIN=local"}
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("govulncheck %s: %w: %s", args[0], err, firstLine(stderr.String()))
		}
		return nil
	}
	return runner{
		extract: func(ctx context.Context, bin string, out io.Writer) error {
			return run(ctx, out, "-mode=extract", bin)
		},
		scan: func(ctx context.Context, ex string, out io.Writer) error {
			return run(ctx, out, "-mode=binary", "-format=json", "-db", cfg.db, ex)
		},
	}
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// container is one running container's image.
type container struct {
	image   string // the pod spec's image reference, as vuln-read knows it
	imageID string // the digest the kubelet resolved
}

func runningImages(ctx context.Context, k *kube.Client) ([]container, error) {
	var out []container
	cont := ""
	for {
		var pl struct {
			Metadata struct {
				Continue string `json:"continue"`
			} `json:"metadata"`
			Items []struct {
				Spec struct {
					Containers     []struct{ Name, Image string } `json:"containers"`
					InitContainers []struct{ Name, Image string } `json:"initContainers"`
				} `json:"spec"`
				Status struct {
					Phase                 string `json:"phase"`
					ContainerStatuses     []struct{ Name, ImageID string }
					InitContainerStatuses []struct{ Name, ImageID string }
				} `json:"status"`
			} `json:"items"`
		}
		path := "/api/v1/pods?limit=500"
		if cont != "" {
			path += "&continue=" + cont
		}
		if err := k.Get(ctx, path, &pl); err != nil {
			return nil, err
		}
		for _, p := range pl.Items {
			if p.Status.Phase != "Running" {
				continue
			}
			ids := map[string]string{}
			for _, s := range append(p.Status.ContainerStatuses, p.Status.InitContainerStatuses...) {
				ids[s.Name] = s.ImageID
			}
			for _, c := range append(p.Spec.Containers, p.Spec.InitContainers...) {
				if id := ids[c.Name]; id != "" {
					out = append(out, container{image: c.Image, imageID: id})
				}
			}
		}
		if cont = pl.Metadata.Continue; cont == "" {
			return out, nil
		}
	}
}

// meta is what the cache keeps per image digest.
type meta struct {
	Ref       string      `json:"ref"`
	Status    string      `json:"status"` // ok, no_go, or a short error
	Binaries  []cachedBin `json:"binaries,omitempty"`
	Extracted time.Time   `json:"extracted"`
	Attempts  int         `json:"attempts,omitempty"`
}

type cachedBin struct {
	Path    string `json:"path"`
	Extract string `json:"extract"` // file name in the digest's cache dir
}

func digestDir(cfg config, digest string) string {
	return filepath.Join(cfg.cache, strings.TrimPrefix(digest, "sha256:"))
}

func loadMeta(cfg config, digest string) (meta, bool) {
	b, err := os.ReadFile(filepath.Join(digestDir(cfg, digest), "meta.json"))
	if err != nil {
		return meta{}, false
	}
	var m meta
	if json.Unmarshal(b, &m) != nil {
		return meta{}, false
	}
	return m, true
}

func saveMeta(cfg config, digest string, m meta) error {
	d := digestDir(cfg, digest)
	if err := os.MkdirAll(d, 0o700); err != nil {
		return err
	}
	b, _ := json.Marshal(m)
	tmp := filepath.Join(d, "meta.json.tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(d, "meta.json"))
}

// extractImage pulls ref and keeps a govulncheck extract of each Go binary.
func extractImage(ctx context.Context, cfg config, reg *registry.Client, gv runner, ref registry.Ref) meta {
	m := meta{Ref: ref.String(), Extracted: time.Now().UTC()}
	fail := func(status string) meta { m.Status = status; return m }
	layers, err := reg.Layers(ctx, ref)
	switch {
	case errors.Is(err, registry.ErrNotAllowed):
		return fail("registry_not_allowed")
	case err != nil:
		return fail("pull_failed: " + firstLine(err.Error()))
	}
	work, err := os.MkdirTemp(cfg.work, "img-")
	if err != nil {
		return fail("work_dir: " + err.Error())
	}
	defer os.RemoveAll(work)
	bins, err := govuln.Extract(len(layers), func(i int) (io.ReadCloser, string, error) {
		rc, err := reg.Blob(ctx, ref, layers[i].Digest)
		return rc, layers[i].MediaType, err
	}, work, cfg.maxBinary)
	switch {
	case errors.Is(err, govuln.ErrUnsupportedLayer):
		return fail("unsupported_layer_compression")
	case err != nil:
		return fail("pull_failed: " + firstLine(err.Error()))
	}
	if len(bins) == 0 {
		return fail("no_go")
	}
	sort.Slice(bins, func(i, j int) bool { return bins[i].Path < bins[j].Path })
	dir := digestDir(cfg, ref.Digest)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fail("cache_dir: " + err.Error())
	}
	for i, b := range bins {
		name := fmt.Sprintf("bin-%d.extract", i)
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
		if err != nil {
			return fail("cache_write: " + err.Error())
		}
		err = gv.extract(ctx, b.File, f)
		f.Close()
		if err != nil {
			// A binary govulncheck can't read (very old Go, unusual
			// layout) is skipped, not fatal for the image.
			os.Remove(filepath.Join(dir, name))
			continue
		}
		m.Binaries = append(m.Binaries, cachedBin{Path: b.Path, Extract: name})
	}
	if len(m.Binaries) == 0 {
		return fail("extract_failed")
	}
	m.Status = "ok"
	return m
}

// Output is the ConfigMap's govuln.json.
type Output struct {
	GeneratedAt    string        `json:"generated_at"`
	ScannerVersion string        `json:"scanner_version,omitempty"`
	DBModified     string        `json:"db_last_modified,omitempty"`
	Images         []ImageResult `json:"images"`
	Truncated      string        `json:"truncated,omitempty"`
}

// ImageResult is one running image digest.
type ImageResult struct {
	Images   []string       `json:"images"` // pod spec references that resolved to it
	Digest   string         `json:"digest"`
	Status   string         `json:"status"` // ok, no_go, pending, or why it couldn't be checked
	Binaries []BinaryResult `json:"binaries,omitempty"`
}

// BinaryResult is one Go binary in an image.
type BinaryResult struct {
	Path string `json:"path"`
	govuln.Result
	Error string `json:"error,omitempty"`
}

func process(ctx context.Context, log *slog.Logger, cfg config, k *kube.Client, reg *registry.Client, gv runner) error {
	conts, err := runningImages(ctx, k)
	if err != nil {
		return fmt.Errorf("list pods: %w", err)
	}
	byDigest := map[string]*img{}
	for _, c := range conts {
		ref, err := registry.ParseImageID(c.imageID)
		key := ref.Digest
		if err != nil {
			key = "unparsed:" + c.imageID
		}
		x := byDigest[key]
		if x == nil {
			x = &img{ref: ref, images: map[string]bool{}}
			if err != nil {
				x.bad = "image_id_unparsed"
			}
			byDigest[key] = x
		}
		x.images[c.image] = true
	}

	out := Output{GeneratedAt: time.Now().UTC().Format(time.RFC3339), Images: []ImageResult{}}
	pulled, scanned := 0, 0
	keys := make([]string, 0, len(byDigest))
	for d := range byDigest {
		keys = append(keys, d)
	}
	sort.Strings(keys)
	for _, d := range keys {
		x := byDigest[d]
		ir := ImageResult{Digest: d, Images: sortedKeys(x.images)}
		if x.bad != "" {
			ir.Status = x.bad
			ir.Digest = ""
			out.Images = append(out.Images, ir)
			continue
		}
		m, ok := loadMeta(cfg, d)
		// Pull new digests, and retry failures (not policy refusals) daily.
		retry := ok && m.Status != "ok" && m.Status != "no_go" && m.Status != "registry_not_allowed" &&
			time.Since(m.Extracted) > 20*time.Hour
		if !ok || retry {
			if pulled >= cfg.maxNew {
				ir.Status = "pending"
				out.Images = append(out.Images, ir)
				continue
			}
			pulled++
			attempts := m.Attempts
			m = extractImage(ctx, cfg, reg, gv, x.ref)
			if m.Status != "ok" && m.Status != "no_go" {
				m.Attempts = attempts + 1
			}
			if err := saveMeta(cfg, d, m); err != nil {
				return fmt.Errorf("cache: %w", err)
			}
			log.Info("extracted", "image", x.ref.String(), "status", m.Status, "go_binaries", len(m.Binaries))
		}
		ir.Status = m.Status
		for _, b := range m.Binaries {
			br := BinaryResult{Path: b.Path}
			if !govuln.PathRe.MatchString(br.Path) {
				br.Path = "(unprintable path)"
			}
			var buf bytes.Buffer
			err := gv.scan(ctx, filepath.Join(digestDir(cfg, d), b.Extract), &buf)
			if err == nil {
				var res govuln.Result
				if res, err = govuln.Parse(&buf); err == nil {
					br.Result = res
					out.ScannerVersion, out.DBModified = res.ScannerVersion, res.DBModified
					scanned++
				}
			}
			if err != nil {
				br.Error = "scan_failed"
				log.Warn("scan failed", "image", x.ref.String(), "path", br.Path, "error", firstLine(err.Error()))
			}
			ir.Binaries = append(ir.Binaries, br)
		}
		out.Images = append(out.Images, ir)
	}

	body, err := fit(&out)
	if err != nil {
		return err
	}
	if err := patchConfigMap(ctx, k, cfg.namespace, cfg.configMap, map[string]string{ConfigMapKey: string(body)}); err != nil {
		return fmt.Errorf("write results: %w", err)
	}
	pruned := prune(cfg, byDigest)
	called, imported := 0, 0
	for _, ir := range out.Images {
		for _, b := range ir.Binaries {
			for _, f := range b.Findings {
				switch f.Level {
				case govuln.Called:
					called++
				case govuln.Imported:
					imported++
				}
			}
		}
	}
	log.Info("run complete", "images", len(out.Images), "pulled", pulled, "binaries_scanned", scanned,
		"findings_called", called, "findings_imported", imported, "pruned", pruned, "bytes", len(body), "version", version)
	return nil
}

// img is one running digest: its ref and the spec images that resolved to it.
type img struct {
	ref    registry.Ref
	images map[string]bool
	bad    string
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// fit encodes out, dropping detail until it fits in a ConfigMap: first the
// symbols, then module-only (required) findings.
func fit(out *Output) ([]byte, error) {
	b, err := json.Marshal(out)
	if err != nil || len(b) <= maxConfigMap {
		return b, err
	}
	for step, drop := range []func(*govuln.Finding) bool{
		func(f *govuln.Finding) bool { f.Symbols = nil; return false },
		func(f *govuln.Finding) bool { return f.Level == govuln.Required },
	} {
		for i := range out.Images {
			for j := range out.Images[i].Binaries {
				fs := out.Images[i].Binaries[j].Findings[:0]
				for _, f := range out.Images[i].Binaries[j].Findings {
					if !drop(&f) {
						fs = append(fs, f)
					}
				}
				out.Images[i].Binaries[j].Findings = fs
			}
		}
		out.Truncated = []string{"symbols", "symbols,required"}[step]
		if b, err = json.Marshal(out); err != nil || len(b) <= maxConfigMap {
			return b, err
		}
	}
	return nil, fmt.Errorf("results are %d bytes even without symbols and module-only findings", len(b))
}

// prune marks every running digest's cache entry as seen now, and deletes
// entries not seen for KEEP_DAYS (a rollback within that window needs no
// pull).
func prune(cfg config, running map[string]*img) int {
	now := time.Now()
	for d := range running {
		os.Chtimes(filepath.Join(digestDir(cfg, d), "meta.json"), now, now)
	}
	entries, err := os.ReadDir(cfg.cache)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if !e.IsDir() || running["sha256:"+e.Name()] != nil {
			continue
		}
		fi, err := os.Stat(filepath.Join(cfg.cache, e.Name(), "meta.json"))
		if err == nil && now.Sub(fi.ModTime()) < time.Duration(cfg.keepDays)*24*time.Hour {
			continue
		}
		if os.RemoveAll(filepath.Join(cfg.cache, e.Name())) == nil {
			n++
		}
	}
	return n
}

func patchConfigMap(ctx context.Context, k *kube.Client, ns, name string, data map[string]string) error {
	body, err := json.Marshal(map[string]any{"data": data})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, k.BaseURL+"/api/v1/namespaces/"+ns+"/configmaps/"+name, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/merge-patch+json")
	req.Header.Set("Accept", "application/json")
	if k.TokenFile != "" {
		tok, err := os.ReadFile(k.TokenFile)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(tok)))
	}
	resp, err := k.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("PATCH: %s", resp.Status)
	}
	return nil
}
