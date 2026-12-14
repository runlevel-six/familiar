// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestDemo runs the real control plane with a made-up site and made-up work
// for the documentation's screenshots (no real site data anywhere). It runs
// only with FAMILIAR_DEMO=1 and then stays up for FAMILIAR_DEMO_HOLD (default
// 10m), serving the front door at FAMILIAR_DEMO_ADDR (default 127.0.0.1:8899)
// through a local stand-in for the sign-on proxy (owner "owner").
func TestDemo(t *testing.T) {
	if os.Getenv("FAMILIAR_DEMO") != "1" {
		t.Skip("FAMILIAR_DEMO=1 runs the screenshot demo")
	}
	s := newStack(t)
	p := filepath.Join(s.dir, "policy.json")
	policy := `{"version":"demo-1","resource_attributes":{},"grant_params":{},"heavy_actions":["sandbox.start"],
 "transfer_actions":["model.invoke","forge.push"],"data":{"admission":{"max_memory_requested_frac":0.92,"max_memory_used_frac":0.85,"max_metrics_age_seconds":120}},
 "templates":[{"id":"tmpl-reasoning","actions":["model.invoke","research.search"]},{"id":"tmpl-builder","actions":["model.invoke","forge.fetch","forge.push"]}],
 "destinations":[{"id":"frontier-api","kind":"model","max_class":"internal-private","enabled":true},
   {"id":"public-search","kind":"search","max_class":"internal-shareable","enabled":true},
   {"id":"forge:github","kind":"forge","max_class":"public","enabled":true}],
 "skills":[],
 "grants":[{"id":"g-home","project":"home-lab","responsibility":"*","authority":"A1","actions":["model.invoke","research.search"],"resources":["model:*","search:*"]},
   {"id":"g-weather","project":"weather-station","responsibility":"*","authority":"A1","actions":["model.invoke","forge.fetch","forge.push"],"resources":["model:*","repo:weather-station"]}],
 "repos":[{"id":"weather-station","project":"weather-station","upstream":"github:example/weather-station","default_branch":"main","context_class":"public","toolchain":"go"}],
 "responsibilities":[{"id":"weekly-review","project":"home-lab","objective":"Weekly review of resource use: report what to right-size.",
   "context_class":"internal-private","every":"168h","offset":"110h","actions":["model.invoke"],"resources":["model:*"],"budget_usd":2.5,"deadline_hours":2}],
 "conditions":{},"rules":[{"id":"models","actions":["model.invoke","research.search"],"effect":"allow"},
   {"id":"builds","actions":["forge.fetch","forge.push"],"effect":"allow"}]}`
	if err := os.WriteFile(p, []byte(policy), 0o600); err != nil {
		t.Fatal(err)
	}
	for i, a := range s.cpArgs {
		if a == "owner1" && i > 0 && s.cpArgs[i-1] == "-owner" {
			s.cpArgs[i] = "owner"
		}
	}
	s.cpArgs = append(s.cpArgs, "-builder-image", "ghcr.io/runlevel-six/familiar-builder-go@sha256:"+strings.Repeat("cd", 32),
		"-forge-url", "http://forge.invalid:8090", "-go-proxy-url", "http://goproxy.invalid:8090")
	s.cp.stop()
	s.restartCP(t)

	owner := func(method, path, body string) map[string]any {
		t.Helper()
		r, err := http.DefaultClient.Do(req(method, s.owner+path, body, map[string]string{"Remote-User": "owner", "Origin": "https://x",
			"X-CSRF-Token": csrfFor(t, s), "Content-Type": "application/json"}))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		var m map[string]any
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &m)
		if r.StatusCode >= 300 {
			t.Fatalf("%s %s: %d %s", method, path, r.StatusCode, b)
		}
		return m
	}
	worker := func(tok, path string, body any) {
		t.Helper()
		j, _ := json.Marshal(body)
		r, err := http.DefaultClient.Do(req("POST", s.workerURL+path, string(j), map[string]string{"Authorization": "Bearer " + tok, "Content-Type": "application/json"}))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if r.StatusCode >= 300 {
			t.Fatalf("worker %s: %d %s", path, r.StatusCode, b)
		}
	}
	text := func(kind, s string) map[string]any {
		return map[string]any{"kind": kind, "content": map[string]string{"text": s}}
	}

	// 1. A design conversation, with a research request and a note proposed.
	owner("POST", "/api/assignments", `{"id":"backups-design","project":"home-lab","context_class":"internal-private","deadline_hours":24,"budget_usd":2,
	 "objective":"How should I back up the weather station's database?"}`)
	wtok, _ := s.cluster.tokens(t, "backups-design")
	worker(wtok, "/w/history", map[string]any{"entries": []any{
		text("assistant", "Short answer: **nightly consistent snapshots plus a weekly restore test**.\n\n"+
			"1. **Snapshot, don't copy.** The database is SQLite; a raw file copy while it writes can be torn. Use its online backup (`.backup` or `VACUUM INTO`) into a staging file, then let your backup tool pick that up.\n"+
			"2. **Keep 14 daily and 8 weekly.** The data is small; the weeklies cover a mistake you notice late.\n"+
			"3. **Test the restore weekly.** Restore the newest snapshot into a scratch volume and run an integrity check. A backup you haven't restored is a hope, not a backup.\n\n"+
			"Open question: whether the off-site copy should be encrypted with a key that lives off the cluster. I asked for public research on the trade-offs (waiting for you).")}})
	worker(wtok, "/w/releases", map[string]any{"brief": "What are current best practices for encrypting off-site backups of a small home server? (1) client-side vs server-side encryption (2) where to keep the key so a compromised server can't delete or decrypt old backups (3) tools that support append-only remote repositories. Cite sources.",
		"destinations": []string{"public-search"}})
	worker(wtok, "/w/knowledge", map[string]any{"kind": "decision", "title": "Back up the weather database with SQLite online backup, nightly",
		"body": "Nightly `VACUUM INTO` snapshot, 14 daily + 8 weekly retained, weekly restore test.", "rationale": "A raw copy of a live SQLite file can be torn."})
	worker(wtok, "/w/finish", map[string]string{"code": "needs_owner"})

	// 2. GIDEON proposes a build and a skill from a conversation.
	owner("POST", "/api/assignments", `{"id":"station-chat","project":"weather-station","context_class":"public","deadline_hours":24,"budget_usd":1,
	 "objective":"The dew point is sometimes above the air temperature on humid nights. Why?"}`)
	ctok, _ := s.cluster.tokens(t, "station-chat")
	worker(ctok, "/w/history", map[string]any{"entries": []any{text("assistant",
		"The sensor reports relative humidity a few percent over 100 near saturation, and the dew-point formula then returns a value above the air temperature. "+
			"The fix is to clamp humidity at 100 before computing the dew point and the heat index. I've proposed it as a build: it needs your approval.")}})
	worker(ctok, "/w/build-proposals", map[string]any{"repo": "weather-station",
		"objective": "Clamp relative humidity above 100% before computing dew point and heat index. Sensors overshoot near saturation, which puts the dew point above the air temperature.",
		"criteria":  "1. DewPoint(t, rh) for rh > 100 equals DewPoint(t, 100).\n2. Values at or below 100 are unchanged.\n3. Table tests cover both."})
	// A skill proposed from recurring work.
	worker(ctok, "/w/skills", map[string]any{"name": "bump-go-dependency", "kind": "runbook", "summary": "Bump one Go module to a fixed version and prove nothing broke.",
		"content":      "1. `go get <module>@<fixed version>`\n2. `go mod tidy`\n3. `go vet ./...` and `go test ./...`\n4. Commit with the advisory ID in the message, then submit the candidate.",
		"capabilities": []string{"model.invoke", "forge.*"}, "tests": "A repo with one vulnerable module: the candidate bumps exactly that module and the verifier's tests pass."})
	worker(ctok, "/w/finish", map[string]string{"code": "needs_owner"})

	// 3. A build waiting for its independent check (last: it holds the one heavy slot).
	owner("POST", "/api/assignments", `{"id":"build-units","project":"weather-station","context_class":"public","deadline_hours":6,"budget_usd":3,
	 "objective":"Move the unit conversions into one internal/units package. They are spread across two packages today; behaviour must not change.",
	 "build":{"repo":"weather-station","criteria":"1. One package holds every conversion, documented and tested.\n2. Existing tests pass unchanged.","verify":["go vet ./...","go test ./..."]}}`)
	btok, _ := s.cluster.tokens(t, "build-units")
	worker(btok, "/w/candidate", map[string]string{"commit": strings.Repeat("3c9f663a", 5)})
	worker(btok, "/w/finish", map[string]string{"code": "done"})

	// A local stand-in for the single sign-on proxy: it adds the owner's
	// identity and the configured origin, so a browser can open the front
	// door. Loopback only; the demo has no real data.
	up, _ := url.Parse(s.owner)
	rp := httputil.NewSingleHostReverseProxy(up)
	rp.FlushInterval = -1 // live updates (server-sent events)
	base := rp.Director
	rp.Director = func(r *http.Request) {
		base(r)
		r.Header.Set("Remote-User", "owner")
		if r.Header.Get("Origin") != "" {
			r.Header.Set("Origin", "https://x")
		}
	}
	addr := os.Getenv("FAMILIAR_DEMO_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8899"
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = http.Serve(ln, rp) }()
	defer ln.Close()
	fmt.Printf("\nDEMO: open http://%s/app/ (signed in as \"owner\"; made-up data)\n", ln.Addr())
	hold := 10 * time.Minute
	if d, err := time.ParseDuration(os.Getenv("FAMILIAR_DEMO_HOLD")); err == nil {
		hold = d
	}
	if f := os.Getenv("FAMILIAR_DEMO_URL_FILE"); f != "" {
		_ = os.WriteFile(f, []byte("http://"+ln.Addr().String()), 0o600)
	}
	// Stop on Ctrl-C or kill as well as at the end of the hold, returning
	// normally so the cleanups stop every process the demo started.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	select {
	case <-ctx.Done():
	case <-time.After(hold):
	}
}

func csrfFor(t *testing.T, s *stack) string {
	t.Helper()
	r, err := http.DefaultClient.Do(req("GET", s.owner+"/api/csrf", "", map[string]string{"Remote-User": "owner"}))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	var m map[string]string
	_ = json.NewDecoder(r.Body).Decode(&m)
	return m["token"]
}
