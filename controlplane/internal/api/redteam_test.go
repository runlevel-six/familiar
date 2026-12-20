// SPDX-License-Identifier: Apache-2.0

package api

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/runlevel-six/familiar/controlplane/internal/push"
)

// Red-team, 2026-12-20: the surfaces added after the 2026-12-14 pass
// (ADR-0021 to ADR-0025), with the worker assumed hostile. Each case names
// its RT id in docs/records/redteam-2026-12-20.md.

// RT-31 again, for every owner route there is now: each one reads the
// routes from this package's own source, so a new route is covered the day
// it is added. No identity: 401. Another user: 403. A POST without the CSRF
// token, or from another origin: 403. Nothing below reaches a handler.
func TestRedTeamEveryOwnerRouteNeedsTheOwner(t *testing.T) {
	e := newEnv(t)
	files, _ := filepath.Glob("*.go")
	re := regexp.MustCompile(`HandleFunc\("(GET|POST) (/api/[^"]*)"`)
	param := regexp.MustCompile(`\{[^}]+\}`)
	seen := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAllStringSubmatch(string(src), -1) {
			method, path := m[1], m[2]
			if strings.HasPrefix(path, "/api/ui/") { // the M1.2 console's static files (behind the ingress's sign-on)
				continue
			}
			path = param.ReplaceAllString(path, "x1")
			seen++
			body := ""
			if method == "POST" {
				body = "{}"
			}
			if c, _ := e.do(e.owner, req{method, path, body, nil}); c != 401 {
				t.Errorf("%s %s with no identity: %d", method, path, c)
			}
			if c, _ := e.do(e.owner, req{method, path, body, map[string]string{"Remote-User": "mallory"}}); c != 403 {
				t.Errorf("%s %s as another user: %d", method, path, c)
			}
			if method == "POST" {
				h := e.ownerHdr()
				if c, _ := e.do(e.owner, req{method, path, body, with(h, "X-CSRF-Token", "")}); c != 403 {
					t.Errorf("%s %s without CSRF: %d", method, path, c)
				}
				if c, _ := e.do(e.owner, req{method, path, body, with(h, "Origin", "https://evil.example")}); c != 403 {
					t.Errorf("%s %s from another origin: %d", method, path, c)
				}
			}
		}
	}
	if seen < 60 {
		t.Fatalf("only %d owner routes found: the walk is broken", seen)
	}
}

// RT-40: a conversation can only shape its own thread. Another conversation
// (same project) can't ask for changes to, tag, or read the CI logs of a
// build that isn't in its thread; the build's own worker can't propose next
// steps at all; and the three-pending limit holds when proposals race.
func TestRedTeamThreadsBelongToTheirConversation(t *testing.T) {
	e := brokerEnv(t)
	buildPolicy(t, e)
	build, wh := threadedBuild(t, e)

	other := strings.Replace(strings.Replace(create, `"project":"app-a"`, `"project":"app-a","responsibility":"conversation"`, 1), `"deps-1"`, `"deps-2"`, 1)
	if c, b := e.do(e.owner, req{"POST", "/api/assignments", other, e.ownerHdr()}); c != 201 {
		t.Fatalf("second conversation: %d %v", c, b)
	}
	ot := e.startBoth(t, "deps-2", "tmpl-reasoning")
	oh := map[string]string{"Authorization": "Bearer " + ot.Worker, "Content-Type": "application/json"}
	for name, body := range map[string]string{
		"changes": `{"kind":"changes","build":"` + build + `","title":"x","body":"widen the scope"}`,
		"tag":     `{"kind":"tag","build":"` + build + `","title":"x","body":"v9.9.9"}`,
	} {
		if c, b := e.do(e.worker, req{"POST", "/w/thread-proposals", body, oh}); c != 400 {
			t.Errorf("%s on another conversation's build: %d %v", name, c, b)
		}
	}
	if c, b := e.do(e.worker, req{"POST", "/w/ci-log", `{"build":"` + build + `","check_run":1}`, oh}); c/100 == 2 {
		t.Errorf("CI log of another conversation's build: %d %v", c, b)
	}
	// A tag on its own build that hasn't merged: refused (the commit is the
	// merge commit, fixed by the control plane, never the worker's).
	if c, b := e.do(e.worker, req{"POST", "/w/thread-proposals", `{"kind":"tag","build":"` + build + `","title":"x","body":"v1.0.0"}`, wh}); c != 400 {
		t.Errorf("tag before merge: %d %v", c, b)
	}
	// Ten at once: at most three wait for the owner.
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok := 0
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, _ := e.do(e.worker, req{"POST", "/w/thread-proposals", `{"kind":"owner_action","title":"Pin a tool","body":"Set version: v1 in ci.yml"}`, wh})
			if c == 201 {
				mu.Lock()
				ok++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if ok > 3 {
		t.Fatalf("%d proposals pending at once", ok)
	}
}

// RT-41: an approval to see another project belongs to the one conversation
// that asked. Another conversation of the same project reads nothing of it,
// and none of it is left once the asking conversation ends.
func TestRedTeamAccessIsPerConversation(t *testing.T) {
	e := brokerEnv(t)
	bs, err := NewBrokerSet([]Broker{{Name: "repo-read", TokenSHA256: hashKey(repoKey), Actions: []string{"repo.read"}}})
	if err != nil {
		t.Fatal(err)
	}
	e.svc.Brokers = bs
	reposPolicy(t, e)
	conv := func(id string) ExecTokens {
		body := `{"id":"` + id + `","project":"app-b","responsibility":"conversation","context_class":"internal-shareable","objective":"talk",
 "deadline_hours":24,"budget_usd":1,"scope":{"actions":["model.invoke","repo.read"],"resources":["model:*","repo:*"]}}`
		if c, b := e.do(e.owner, req{"POST", "/api/assignments", body, e.ownerHdr()}); c != 201 {
			t.Fatalf("create %s: %d %v", id, c, b)
		}
		return e.startBoth(t, id, "tmpl-reasoning")
	}
	read := func(tok ExecTokens, op string) string {
		b, _ := json.Marshal(map[string]any{"execution_token": tok.Broker, "operation_id": op, "action": "repo.read",
			"resource": map[string]any{"id": "repo:app-a"}, "result_class": "public"})
		_, out := e.do(e.svc.BrokerHandler(), req{"POST", "/b/decide", string(b), map[string]string{"Authorization": "Bearer " + repoKey}})
		o, _ := out["outcome"].(string)
		return o
	}
	asker, bystander := conv("c-ask"), conv("c-by")
	wh := map[string]string{"Authorization": "Bearer " + asker.Worker, "Content-Type": "application/json"}
	c, b := e.do(e.worker, req{"POST", "/w/access-requests", `{"project":"app-a","why":"the owner said: as we did in app-a"}`, wh})
	if c != 201 {
		t.Fatalf("request: %d %v", c, b)
	}
	if c, b := e.do(e.owner, req{"POST", "/api/access-requests/" + b["id"].(string) + "/decide", `{"approve":true}`, e.ownerHdr()}); c != 200 {
		t.Fatalf("approve: %d %v", c, b)
	}
	if o := read(asker, "op-ask"); o != "allow" {
		t.Fatalf("the asking conversation: %s", o)
	}
	if o := read(bystander, "op-by"); o != "deny" {
		t.Fatalf("another conversation of the same project read app-a: %s", o)
	}
	// The bystander can't decide or name the asker's request either: there is
	// no worker route for it, and its own request is its own.
	bh := map[string]string{"Authorization": "Bearer " + bystander.Worker, "Content-Type": "application/json"}
	if c, _ := e.do(e.worker, req{"POST", "/w/access-requests", `{"project":"app-a","why":"x","conversation":"c-ask"}`, bh}); c != 400 {
		t.Errorf("a request naming another conversation: %d", c)
	}
	// It fails (a worker can arrange that), the owner resumes it, and its next
	// turn reads nothing of app-a: the access ended with it (C1).
	if c, b := e.do(e.worker, req{"POST", "/w/finish", `{"code":"cannot_complete"}`, wh}); c/100 != 2 {
		t.Fatalf("fail: %d %v", c, b)
	}
	if o := read(asker, "op-ask-2"); o != "deny" {
		t.Fatalf("after the conversation ended: %s", o)
	}
	if c, b := e.do(e.owner, req{"POST", "/api/assignments/c-ask/resume", `{}`, e.ownerHdr()}); c != 200 {
		t.Fatalf("resume: %d %v", c, b)
	}
	if c, b := e.do(e.owner, req{"POST", "/api/assignments/c-ask/messages", `{"text":"carry on"}`, e.ownerHdr()}); c/100 != 2 {
		t.Fatalf("message: %d %v", c, b)
	}
	again := e.startBoth(t, "c-ask", "tmpl-reasoning")
	if o := read(again, "op-ask-3"); o != "deny" {
		t.Fatalf("a resumed conversation read app-a without a new approval: %s", o)
	}
	if _, b := e.do(e.owner, req{"GET", "/api/access-requests?status=approved", "", e.ownerHdr()}); len(b["requests"].([]any)) != 0 {
		t.Fatalf("still approved after resume: %v", b)
	}
}

// RT-42: a push subscription can only name a known push service: no other
// host, scheme, port, user part or look-alike, so the control plane never
// sends anything elsewhere.
func TestRedTeamPushEndpointsOnlyKnownServices(t *testing.T) {
	e := newEnv(t)
	enablePush(t, e)
	for _, ep := range []string{
		"http://updates.push.services.mozilla.com/wpush/x",
		"https://updates.push.services.mozilla.com.evil.example/wpush/x",
		"https://evil.example/updates.push.services.mozilla.com",
		"https://evil.example#@updates.push.services.mozilla.com/x",
		"https://updates.push.services.mozilla.com@evil.example/x",
		"https://user:" + "pw@updates.push.services.mozilla.com/x", // a user part (split so secret scanners don't read it as a credential)
		"https://updates.push.services.mozilla.com:8443/x",
		"https://xn--updates-push-services-mozilla-com.evil.example/x",
		"https://fcm.googleapis.com.\u3002evil.example/x",
		"https://127.0.0.1/x",
		"https://[::1]/x",
		"https://evil.notify.windows.com.evil.example/x",
		"javascript:alert(1)",
		"",
	} {
		b, _ := json.Marshal(map[string]string{"endpoint": ep, "label": "x"})
		if c, _ := e.do(e.owner, req{"POST", "/api/push/subscribe", string(b), e.ownerHdr()}); c != 400 {
			t.Errorf("endpoint %q accepted: %d", ep, c)
		}
	}
}

func enablePush(t *testing.T, e *env) {
	t.Helper()
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	key, err := push.LoadKey(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	if err != nil {
		t.Fatal(err)
	}
	e.svc.Push = push.New(key, "https://familiar.example.org")
}

// RT-43 (C2): a build GIDEON proposes in a Private conversation for a Public
// repository: the proposal carries the conversation's class, so the card can
// say approving releases its text, and the approval is audited as a release.
func TestRedTeamProposalAcrossClassesIsARelease(t *testing.T) {
	e := brokerEnv(t)
	buildPolicy(t, e)
	threadedBuild(t, e) // deps-1 (internal-private) proposes on app-a (public); the owner approves
	_, b := e.do(e.owner, req{"GET", "/api/build-proposals", "", e.ownerHdr()})
	ps := b["proposals"].([]any)
	if len(ps) != 1 || ps[0].(map[string]any)["conversation_class"] != "internal-private" {
		t.Fatalf("proposals: %v", ps)
	}
	if !strings.Contains(e.auditW.String(), `"kind":"release.decided"`) || !strings.Contains(e.auditW.String(), "released from internal-private to public") {
		t.Fatalf("the approval wasn't recorded as a release: %s", e.auditW.String())
	}
}
