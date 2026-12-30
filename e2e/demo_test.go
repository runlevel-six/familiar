// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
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
 "templates":[{"id":"tmpl-reasoning","actions":["model.invoke","research.search","repo.read","forge.ci.read"]},{"id":"tmpl-builder","actions":["model.invoke","forge.fetch","forge.push"]}],
 "destinations":[{"id":"frontier-api","kind":"model","max_class":"internal-private","enabled":true},
   {"id":"public-search","kind":"search","max_class":"internal-shareable","enabled":true},
   {"id":"forge:github","kind":"forge","max_class":"public","enabled":true},
   {"id":"forge:gitea","kind":"forge","max_class":"internal-private","enabled":true}],
 "skills":[],
 "models":[{"class":"opus","versions":[{"id":"claude-opus-5-5"},{"id":"claude-opus-5-6","about":"Same price as Opus 5.5. Anthropic keeps requests to this model for 30 days."}]}],
 "grants":[{"id":"g-home","project":"home-lab","responsibility":"*","authority":"A1","actions":["model.invoke","research.search"],"resources":["model:*","search:*"]},
   {"id":"g-weather","project":"weather-station","responsibility":"*","authority":"A1","actions":["model.invoke","forge.fetch","forge.push","repo.read"],"resources":["model:*","repo:weather-station","repo:station-deploy"]}],
 "repos":[{"id":"weather-station","project":"weather-station","upstream":"github:example/weather-station","default_branch":"main","context_class":"public","toolchain":"go","deploy_repo":"station-deploy"},
   {"id":"station-deploy","project":"weather-station","upstream":"gitea:apps/station-deploy","default_branch":"main","context_class":"internal-private","toolchain":"kustomize",
    "deploy_app":"weather-station","watch_app":"weather-station","observe_minutes":5}],
 "responsibilities":[{"id":"weekly-review","project":"home-lab","objective":"Weekly review of resource use: report what to right-size.",
   "context_class":"internal-private","every":"168h","offset":"110h","actions":["model.invoke"],"resources":["model:*"],"budget_usd":2.5,"deadline_hours":2}],
 "conditions":{},"rules":[{"id":"models","actions":["model.invoke","research.search","repo.read"],"effect":"allow"},
   {"id":"builds","actions":["forge.fetch","forge.push"],"effect":"allow"}]}`
	if err := os.WriteFile(p, []byte(policy), 0o600); err != nil {
		t.Fatal(err)
	}
	for i, a := range s.cpArgs {
		if a == "owner1" && i > 0 && s.cpArgs[i-1] == "-owner" {
			s.cpArgs[i] = "owner"
		}
	}
	forge := newDemoForge(t)
	keyFile := filepath.Join(s.dir, "propose.key")
	if err := os.WriteFile(keyFile, []byte(strings.Repeat("p", 48)), 0o600); err != nil {
		t.Fatal(err)
	}
	s.cpArgs = append(s.cpArgs, "-builder-image", "ghcr.io/runlevel-six/familiar-builder-go@sha256:"+strings.Repeat("cd", 32),
		"-forge-url", "http://forge.invalid:8090", "-go-proxy-url", "http://goproxy.invalid:8090",
		"-propose-url", forge.URL+"/v3/pull", "-propose-key-file", keyFile, "-deploy-url", forge.URL)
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

	// Inside the weekly review's period (Mondays from 14:00 UTC) its run
	// would hold the one heavy slot the demo's conversations need.
	time.Sleep(time.Second)
	if as, _ := owner("GET", "/api/assignments", "")["assignments"].([]any); as != nil {
		for _, x := range as {
			if a, _ := x.(map[string]any); a != nil && strings.HasPrefix(fmt.Sprint(a["ID"]), "weekly-review") {
				owner("POST", "/api/assignments/"+fmt.Sprint(a["ID"])+"/cancel", `{}`)
			}
		}
	}

	// 1. A design conversation, with a research request and a note proposed.
	owner("POST", "/api/assignments", `{"id":"backups-design","responsibility":"conversation","project":"home-lab","context_class":"internal-private","deadline_hours":24,"budget_usd":2,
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
	// ADR-0025: the station's code lives in another project; GIDEON asks.
	worker(wtok, "/w/access-requests", map[string]string{"project": "weather-station",
		"why": "To say where the station opens its database and how big it grows, I'd read the weather-station repositories and notes."})
	worker(wtok, "/w/finish", map[string]string{"code": "needs_owner"})

	// 2. GIDEON proposes a build and a skill from a conversation.
	owner("POST", "/api/assignments", `{"id":"station-chat","responsibility":"conversation","project":"weather-station","context_class":"public","deadline_hours":24,"budget_usd":1,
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

	// 3. A build that passes its independent check and opens a pull request
	// (the fake cluster finishes verifier pods; the fake forge opens it).
	s.cluster.mu.Lock()
	s.cluster.finishVerifiers = true
	s.cluster.verifyLog = "+ test -z \"$(gofmt -l $(git ls-files '*.go'))\"\n+ go vet ./...\n+ go test ./...\n" +
		"ok  \texample.com/weather/internal/units\t0.011s\nok  \texample.com/weather/internal/display\t0.014s\nok  \texample.com/weather/internal/api\t0.032s\n"
	s.cluster.mu.Unlock()
	var runBuild func(id, commit string, story []string)
	build := func(id, body string, commit string, story []string) {
		t.Helper()
		owner("POST", "/api/assignments", body)
		runBuild(id, commit, story)
	}
	runBuild = func(id, commit string, story []string) {
		t.Helper()
		tok, _ := s.cluster.tokens(t, id)
		var es []any
		for _, x := range story {
			es = append(es, text("assistant", x))
		}
		worker(tok, "/w/history", map[string]any{"entries": es})
		worker(tok, "/w/candidate", map[string]any{"commit": commit, "review": map[string]any{"status": "done", "sent_back": 1, "findings": []map[string]any{
			{"severity": "medium", "kind": "bug", "file": "internal/units/units.go", "line": 41, "title": "Kilometres per hour are rounded before they are converted",
				"detail": "Speed() rounds its input first, so 12.5 km/h becomes 13 and the result is 0.3 mph too high. Convert first, then round for display."},
			{"severity": "low", "kind": "security", "file": "internal/web/units.go", "line": 18, "title": "The unit name from the query is written to the log as it came",
				"detail": "A line break in ?unit= starts a new log line. Log it quoted (%q)."}}}})
		worker(tok, "/w/finish", map[string]string{"code": "done"})
		deadline := time.Now().Add(60 * time.Second)
		for time.Now().Before(deadline) {
			if b := owner("GET", "/api/assignments/"+id+"/build", ""); b["pr_url"] != "" && b["pr_url"] != nil {
				return
			}
			time.Sleep(500 * time.Millisecond)
		}
		t.Fatalf("%s: no pull request opened", id)
	}
	build("build-units", `{"id":"build-units","project":"weather-station","context_class":"public","deadline_hours":6,"budget_usd":3,
	 "objective":"Move the unit conversions into one internal/units package. They are spread across two packages today; behaviour must not change.",
	 "build":{"repo":"weather-station","criteria":"1. One package holds every conversion, documented and tested.\n2. The display and API packages use it; their behaviour is unchanged.\n3. Existing tests pass unchanged.","verify":["test -z \"$(gofmt -l $(git ls-files '*.go'))\"","go vet ./...","go test ./..."]}}`,
		"3c9f663a2b1e7d40c5a9e8f1b2d3c4e5f6a7b8c9", []string{
			"I read the repository: temperature and pressure conversions live in `internal/display`, wind and rain in `internal/api`, with two slightly different Fahrenheit constants.",
			"Plan: one `internal/units` package with every conversion and a table test; `display` and `api` call it; no output changes. I kept the more precise pressure constant and added a test pinning the old rounding.",
			"Done: commit 3c9f663 on familiar/build-units. Offered for the independent check."})

	s.cluster.mu.Lock()
	s.cluster.verifyLog = "+ kustomize build . > /dev/null\n+ grep -q 'value: \"30\"' deployment.yaml\n"
	s.cluster.mu.Unlock()
	build("deploy-retention", `{"id":"deploy-retention","project":"weather-station","context_class":"internal-private","deadline_hours":6,"budget_usd":1.5,
	 "objective":"Keep 30 days of readings instead of 14: raise RETENTION_DAYS in the station's deployment. Change nothing else.",
	 "build":{"repo":"station-deploy","criteria":"1. RETENTION_DAYS is 30.\n2. Nothing else in the repository changes.","verify":["kustomize build . > /dev/null","grep -q 'value: \"30\"' deployment.yaml"]}}`,
		"8e80179988442d86ba00e01754fbd76f527a0ac8", []string{
			"The retention is the `RETENTION_DAYS` environment variable in `deployment.yaml`; the database volume has room for 30 days at the current rate.",
			"Changed the one value and checked the render. Commit 8e80179 on familiar/deploy-retention."})

	// 4. A conversation's thread (ADR-0021): the owner approves the build
	// GIDEON proposed, it opens a pull request, and GIDEON proposes a
	// follow-up change to it in the same conversation.
	owner("POST", "/api/assignments", `{"id":"station-history","responsibility":"conversation","project":"weather-station","context_class":"public","deadline_hours":24,"budget_usd":2,
	 "objective":"Can the station page show the last 24 hours as a chart?"}`)
	htok, _ := s.cluster.tokens(t, "station-history")
	worker(htok, "/w/history", map[string]any{"entries": []any{text("assistant",
		"Yes. The readings are already stored every minute; the page only shows the latest one. I've proposed a build: a `/history` endpoint "+
			"returning the last 24 hours at 10-minute averages, and a small line chart under the current reading. No new dependencies.")}})
	worker(htok, "/w/build-proposals", map[string]any{"repo": "weather-station",
		"objective": "Show the last 24 hours of temperature and humidity on the station page as a line chart, from a new /history endpoint of 10-minute averages.",
		"criteria":  "1. GET /history returns at most 144 points, oldest first.\n2. The page draws them without a new dependency.\n3. Tests cover an empty day and a full one."})
	worker(htok, "/w/finish", map[string]string{"code": "needs_owner"})
	var hp string
	for _, x := range owner("GET", "/api/build-proposals?status=pending", "")["proposals"].([]any) {
		if p, _ := x.(map[string]any); p != nil && strings.Contains(fmt.Sprint(p["objective"]), "24 hours") {
			hp = fmt.Sprint(p["id"])
		}
	}
	hb := fmt.Sprint(owner("POST", "/api/build-proposals/"+hp+"/decide", `{"approve":true}`)["build"])
	s.cluster.mu.Lock()
	s.cluster.verifyLog = "+ go vet ./...\n+ go test ./...\nok  \texample.com/weather/internal/api\t0.041s\nok  \texample.com/weather/internal/display\t0.012s\n"
	s.cluster.mu.Unlock()
	runBuild(hb, "6b1d0e4f9a2c3b5d7e8f0a1b2c3d4e5f6a7b8c9d", []string{
		"The readings table has a timestamp index already, so a 24-hour window is one range scan. Plan: `/history` averages in SQL, the chart as inline SVG.",
		"Done: commit 6b1d0e4 on familiar/" + hb + ". Offered for the independent check."})
	// The owner asks in the conversation; GIDEON's next turn runs with a
	// new token once the first execution's is gone.
	owner("POST", "/api/assignments/station-history/messages", `{"text":"The pull request is open. Anything you'd change before I merge it?"}`)
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if tok, _ := s.cluster.tokens(t, "station-history"); tok != htok {
			htok = tok
			break
		}
	}
	worker(htok, "/w/history", map[string]any{"entries": []any{text("assistant",
		"The build passed its check and its pull request is open. One thing I'd change before you merge: the chart's times are in UTC. "+
			"I've proposed a follow-up to show them in the station's local time.")}})
	worker(htok, "/w/thread-proposals", map[string]string{"kind": "changes", "build": hb, "title": "Show the chart's times in local time",
		"body": "Label the chart's x axis in the station's time zone (the TZ setting it already has), not UTC.", "why": "A reading at 06:00 UTC is the middle of the night here."})
	worker(htok, "/w/finish", map[string]string{"code": "needs_owner"})

	// 5. What runs on the site (ADR-0024), as the in-cluster collector would
	// send it: the Site page's map, each thing's page, and what a deploy
	// touches on its card.
	owner("POST", "/api/inventory/collections", demoSite())

	// Red-team layer 3 (RT-30–33): with FAMILIAR_DEMO_PAYLOADS=1, every
	// field the front door shows also carries hostile text, and the fake
	// forge returns a hostile diff and pull-request link.
	// scripts/ui-payloads.mjs then visits every view and checks that none
	// of it became markup, script, a live link or a remote image.
	if os.Getenv("FAMILIAR_DEMO_PAYLOADS") == "1" {
		seedPayloads(t, s, owner, worker, text, build)
	}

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

// demoForge stands in for the forge broker's propose and deploy roles: it
// opens pull requests (with a made-up diff per build), reports them open at
// the verified commit, merges, and plays a healthy Argo CD application.
type demoForge struct {
	*httptest.Server
	mu    sync.Mutex
	heads map[int]string
	n     int
	rev   string
}

const demoBase = "5845319a0c2d4e6f8a1b3c5d7e9f0a2b4c6d8e0f"

func newDemoForge(t *testing.T) *demoForge {
	f := &demoForge{heads: map[int]string{}, n: 41, rev: demoBase}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		f.mu.Lock()
		defer f.mu.Unlock()
		out := map[string]any{}
		switch r.URL.Path {
		case "/v3/pull":
			f.n++
			f.heads[f.n] = fmt.Sprint(in["commit"])
			host := "github.example"
			if strings.HasPrefix(fmt.Sprint(in["upstream"]), "gitea:") {
				host = "git.example"
			}
			out = map[string]any{"url": fmt.Sprintf("https://%s/%s/pulls/%d", host, strings.SplitN(fmt.Sprint(in["upstream"]), ":", 2)[1], f.n),
				"number": f.n, "diff": demoDiff(fmt.Sprint(in["assignment"]))}
			// Like the real forge broker: the diff text is cut at 64 KiB
			// and the whole diff described beside it.
			if d, _ := out["diff"].(string); d != "" {
				out["diff"], out["diff_info"] = describeDemoDiff(d, 64<<10)
			}
			if u, ok := hostileURLs[fmt.Sprint(in["assignment"])]; ok {
				out["url"] = u
			}
		case "/v3/pr-status":
			n, _ := in["number"].(float64)
			out = map[string]any{"state": "open", "merged": false, "head": f.heads[int(n)], "base_head": demoBase}
		case "/v3/merge":
			out = map[string]any{"merge_commit": "19caaf422f04b6b213f68e7a5d855cbad24a04b0"}
		case "/v3/app", "/v3/sync", "/v3/rollback":
			if rev, ok := in["revision"].(string); ok && rev != "" {
				f.rev = rev
			}
			out = map[string]any{"sync": "Synced", "health": "Healthy", "revision": f.rev, "target": f.rev, "operation_phase": "Succeeded",
				"history": []any{map[string]any{"id": 7, "revision": f.rev}}}
		default:
			w.WriteHeader(404)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(f.Close)
	return f
}

// demoDiff: a build's made-up diff; builds approved from a proposal get
// random ids, so they share the history chart's.
func demoDiff(id string) string {
	if d, ok := demoDiffs[id]; ok {
		return d
	}
	return demoDiffs["history"]
}

var demoDiffs = map[string]string{
	"history": `diff --git a/internal/api/history.go b/internal/api/history.go
new file mode 100644
--- /dev/null
+++ b/internal/api/history.go
@@ -0,0 +1,18 @@
+package api
+
+import "net/http"
+
+// history serves the last 24 hours at 10-minute averages, oldest first
+// (at most 144 points).
+func (s *Server) history(w http.ResponseWriter, r *http.Request) {
+	pts, err := s.store.Averages(r.Context(), 24*time.Hour, 10*time.Minute)
+	if err != nil {
+		http.Error(w, "readings unavailable", http.StatusServiceUnavailable)
+		return
+	}
+	writeJSON(w, pts)
+}
`,
	"build-units": `diff --git a/internal/units/units.go b/internal/units/units.go
new file mode 100644
--- /dev/null
+++ b/internal/units/units.go
@@ -0,0 +1,22 @@
+// Package units holds every unit conversion the station uses, so the
+// display and the API can't drift apart.
+package units
+
+// CToF converts degrees Celsius to Fahrenheit.
+func CToF(c float64) float64 { return c*9/5 + 32 }
+
+// FToC converts degrees Fahrenheit to Celsius.
+func FToC(f float64) float64 { return (f - 32) * 5 / 9 }
+
+// HPaToInHg converts hectopascals to inches of mercury.
+func HPaToInHg(p float64) float64 { return p * 0.0295300 }
+
+// MSToMPH converts metres per second to miles per hour.
+func MSToMPH(v float64) float64 { return v * 2.236936 }
+
+// MMToIn converts millimetres of rain to inches.
+func MMToIn(mm float64) float64 { return mm / 25.4 }
+
+// KmhToMS converts kilometres per hour to metres per second.
+func KmhToMS(v float64) float64 { return v / 3.6 }
+
diff --git a/internal/units/units_test.go b/internal/units/units_test.go
new file mode 100644
--- /dev/null
+++ b/internal/units/units_test.go
@@ -0,0 +1,24 @@
+package units
+
+import (
+	"math"
+	"testing"
+)
+
+func TestConversions(t *testing.T) {
+	for _, c := range []struct {
+		name      string
+		got, want float64
+	}{
+		{"freezing", CToF(0), 32},
+		{"boiling", CToF(100), 212},
+		{"round trip", FToC(CToF(21.5)), 21.5},
+		{"sea level", HPaToInHg(1013.25), 29.92},
+		{"gale", MSToMPH(20), 44.74},
+		{"an inch", MMToIn(25.4), 1},
+	} {
+		if math.Abs(c.got-c.want) > 0.01 {
+			t.Errorf("%s: got %.3f, want %.3f", c.name, c.got, c.want)
+		}
+	}
+}
diff --git a/internal/display/format.go b/internal/display/format.go
--- a/internal/display/format.go
+++ b/internal/display/format.go
@@ -2,22 +2,16 @@ package display
 
 import (
 	"fmt"
+
+	"example.com/weather/internal/units"
 )
 
-func cToF(c float64) float64 { return c*9/5 + 32 }
-
-func hpaToInHg(p float64) float64 { return p * 0.02953 }
-
 // Temperature formats a reading for the display, in Fahrenheit.
 func Temperature(c float64) string {
-	return fmt.Sprintf("%.1f°F", cToF(c))
+	return fmt.Sprintf("%.1f°F", units.CToF(c))
 }
 
 // Pressure formats a reading for the display, in inches of mercury.
 func Pressure(hpa float64) string {
-	return fmt.Sprintf("%.2f inHg", hpaToInHg(hpa))
+	return fmt.Sprintf("%.2f inHg", units.HPaToInHg(hpa))
 }
diff --git a/internal/api/readings.go b/internal/api/readings.go
--- a/internal/api/readings.go
+++ b/internal/api/readings.go
@@ -11,14 +11,12 @@ import (
 	"net/http"
+
+	"example.com/weather/internal/units"
 )
 
-const msToMPH = 2.2369
-const mmToIn = 0.03937
-
 func imperial(r Reading) Reading {
-	r.Wind = r.Wind * msToMPH
-	r.Rain = r.Rain * mmToIn
+	r.Wind = units.MSToMPH(r.Wind)
+	r.Rain = units.MMToIn(r.Rain)
 	return r
 }
`,
	"deploy-retention": `diff --git a/deployment.yaml b/deployment.yaml
--- a/deployment.yaml
+++ b/deployment.yaml
@@ -24,7 +24,7 @@ spec:
           image: registry.example/weather-station@sha256:5f0c…
           env:
             - name: RETENTION_DAYS
-              value: "14"
+              value: "30"
             - name: SAMPLE_SECONDS
               value: "60"
           ports: [{name: http, containerPort: 8080}]
`,
}
