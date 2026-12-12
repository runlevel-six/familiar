// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/controller"
	"github.com/runlevel-six/familiar/controlplane/internal/policy"
)

func (e *env) raw(h http.Handler, method, path, body string, hdr map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, r)
	return rr
}

func sha(s string) string { h := sha256.Sum256([]byte(s)); return "sha256:" + hex.EncodeToString(h[:]) }

func TestArtifacts(t *testing.T) {
	e := brokerEnv(t)
	e.svc.ArtifactLimits = controller.ArtifactLimits{MaxBytes: 1024, QuotaBytes: 2048, MaxCount: 3}
	mk := func(id, class string) string {
		body := strings.NewReplacer("deps-1", id, "internal-private", class).Replace(depsAssignment)
		if code, b := e.do(e.owner, req{"POST", "/api/assignments", body, e.ownerHdr()}); code != 201 {
			t.Fatalf("%d %v", code, b)
		}
		return e.startBoth(t, id, "tmpl-builder").Worker
	}
	tokA := mk("art-a", "internal-shareable")
	tokB := mk("art-b", "internal-shareable")
	w := func(tok string, extra ...string) map[string]string {
		m := map[string]string{"Authorization": "Bearer " + tok}
		for i := 0; i+1 < len(extra); i += 2 {
			m[extra[i]] = extra[i+1]
		}
		return m
	}

	// Store and read back; the label is the assignment's class.
	rr := e.raw(e.worker, "POST", "/w/artifacts", "report one", w(tokA, "Content-Type", "text/markdown; charset=utf-8"))
	if rr.Code != 201 || !strings.Contains(rr.Body.String(), sha("report one")) || !strings.Contains(rr.Body.String(), `"class":"internal-shareable"`) {
		t.Fatalf("put: %d %s", rr.Code, rr.Body)
	}
	rr = e.raw(e.worker, "GET", "/w/artifacts/"+sha("report one"), "", w(tokA))
	if rr.Code != 200 || rr.Body.String() != "report one" || rr.Header().Get("X-Artifact-Class") != "internal-shareable" || rr.Header().Get("X-Artifact-Media-Type") != "text/markdown" {
		t.Fatalf("get: %d %v %s", rr.Code, rr.Header(), rr.Body)
	}
	// Another assignment's worker: indistinguishable from missing.
	if rr := e.raw(e.worker, "GET", "/w/artifacts/"+sha("report one"), "", w(tokB)); rr.Code != 404 {
		t.Fatalf("cross-assignment read: %d", rr.Code)
	}
	if rr := e.raw(e.worker, "GET", "/w/artifacts/"+sha("never stored"), "", w(tokA)); rr.Code != 404 {
		t.Fatalf("missing: %d", rr.Code)
	}
	// Labels: a lower requested class is ignored; a higher one raises the
	// artifact and the assignment.
	rr = e.raw(e.worker, "POST", "/w/artifacts", "public-looking", w(tokA, "X-Artifact-Class", "public"))
	if !strings.Contains(rr.Body.String(), `"class":"internal-shareable"`) {
		t.Fatalf("label lowered: %s", rr.Body)
	}
	rr = e.raw(e.worker, "POST", "/w/artifacts", "has private bits", w(tokA, "X-Artifact-Class", "confidential"))
	if !strings.Contains(rr.Body.String(), `"class":"confidential"`) {
		t.Fatalf("label not raised: %s", rr.Body)
	}
	if a, _ := e.svc.Ctl.Get(context.Background(), "art-a"); a.ContextClass != "confidential" {
		t.Fatalf("assignment class %s", a.ContextClass)
	}
	// Re-storing the same content at a lower class keeps the higher label.
	rr = e.raw(e.worker, "POST", "/w/artifacts", "has private bits", w(tokA, "X-Artifact-Class", "public"))
	if rr.Code != 201 || !strings.Contains(rr.Body.String(), `"class":"confidential"`) {
		t.Fatalf("relabel: %d %s", rr.Code, rr.Body)
	}
	for name, c := range map[string]struct {
		body string
		hdr  map[string]string
		want int
	}{
		"invented class":    {"x", w(tokA, "X-Artifact-Class", "top-secret"), 400},
		"bad media type":    {"x", w(tokA, "Content-Type", "text/html<script>"), 400},
		"too large":         {strings.Repeat("x", 1025), w(tokA), 413},
		"count quota":       {"fourth artifact", w(tokA), 507},
		"no token":          {"x", nil, 401},
		"other key's token": {"x", w("e1.forged.token"), 401},
	} {
		if rr := e.raw(e.worker, "POST", "/w/artifacts", c.body, c.hdr); rr.Code != c.want {
			t.Errorf("%s: %d %s", name, rr.Code, rr.Body)
		}
	}
	// Byte quota on the other assignment.
	_ = e.raw(e.worker, "POST", "/w/artifacts", strings.Repeat("a", 1000), w(tokB))
	_ = e.raw(e.worker, "POST", "/w/artifacts", strings.Repeat("b", 1000), w(tokB))
	if rr := e.raw(e.worker, "POST", "/w/artifacts", strings.Repeat("c", 100), w(tokB)); rr.Code != 507 {
		t.Fatalf("byte quota: %d", rr.Code)
	}

	// Checkpoints must name a stored artifact of the same assignment.
	if c, _ := e.do(e.worker, req{"POST", "/w/checkpoint", `{"artifact":"` + sha(strings.Repeat("a", 1000)) + `"}`, w(tokA)}); c != 400 {
		t.Fatalf("checkpoint of another assignment's artifact: %d", c)
	}
	if c, _ := e.do(e.worker, req{"POST", "/w/checkpoint", `{"artifact":"` + sha("report one") + `"}`, w(tokA)}); c != 200 {
		t.Fatalf("checkpoint: %d", c)
	}

	// The owner downloads: never rendered by the browser, and audited.
	own := map[string]string{"Remote-User": "owner1"}
	rr = e.raw(e.owner, "GET", "/api/assignments/art-a/artifacts/"+sha("has private bits"), "", own)
	h := rr.Header()
	if rr.Code != 200 || rr.Body.String() != "has private bits" || h.Get("Content-Type") != "application/octet-stream" ||
		h.Get("Content-Disposition") != "attachment" || h.Get("X-Content-Type-Options") != "nosniff" ||
		!strings.HasPrefix(h.Get("Content-Security-Policy"), "sandbox") || h.Get("X-Artifact-Class") != "confidential" {
		t.Fatalf("owner download: %d %v", rr.Code, h)
	}
	if rr := e.raw(e.owner, "GET", "/api/assignments/art-a/artifacts/"+sha("has private bits"), "", map[string]string{"Remote-User": "mallory"}); rr.Code != 403 {
		t.Fatalf("non-owner download: %d", rr.Code)
	}
	if code, b := e.do(e.owner, req{"GET", "/api/assignments/art-a/artifacts", "", own}); code != 200 || len(b["artifacts"].([]any)) != 3 {
		t.Fatalf("list: %d %v", code, b)
	}
	if !strings.Contains(e.auditW.String(), `"kind":"artifact.read","actor":"owner:owner1"`) || !strings.Contains(e.auditW.String(), `"kind":"artifact.stored"`) {
		t.Fatal("artifact access not audited")
	}

	// A dead execution can't store.
	_, _ = e.svc.Ctl.Cancel(context.Background(), "art-a", "test")
	if rr := e.raw(e.worker, "POST", "/w/artifacts", "late", w(tokA)); rr.Code != 401 {
		t.Fatalf("cancelled execution stored: %d", rr.Code)
	}
	// Retention: only finished assignments' artifacts expire.
	n, err := e.svc.Ctl.ExpireArtifacts(context.Background(), e.clk.Add(time.Hour))
	if err != nil || n != 3 {
		t.Fatalf("expired %d %v", n, err)
	}
	if l, _ := e.svc.Ctl.ListArtifacts(context.Background(), "art-b"); len(l) != 2 {
		t.Fatalf("running assignment's artifacts expired: %d left", len(l))
	}
}

// A class a broker reports sticks to the assignment (S-07): a later model
// call without it is still judged at the raised class.
func TestBrokerClassRaisePersists(t *testing.T) {
	e := brokerEnv(t)
	body := `{"id":"res-1","project":"app-a","responsibility":"research","context_class":"internal-shareable","objective":"x",
 "deadline_hours":1,"budget_usd":1,"light":true,"scope":{"actions":["model.invoke"],"resources":["model:*"]}}`
	e.do(e.owner, req{"POST", "/api/assignments", body, e.ownerHdr()})
	tok := e.startTemplate(t, "res-1", "tmpl-reasoning")
	bs, _ := NewBrokerSet([]Broker{{Name: "model-gate", TokenSHA256: hashKey("gate-key-0123456789abcdef"), Actions: []string{"model.invoke"}}})
	e.svc.Brokers = bs
	m := func(extra ...any) map[string]any {
		return call(tok, "r", "model.invoke", map[string]any{"id": "model:m"}, append([]any{"destination_id", "frontier-api"}, extra...)...)
	}
	if _, d := e.decide(t, "gate-key-0123456789abcdef", m()); d.Outcome != policy.Allow {
		t.Fatalf("before: %+v", d)
	}
	if _, d := e.decide(t, "gate-key-0123456789abcdef", m("context_class", "confidential")); d.Outcome != policy.Deny {
		t.Fatalf("raised: %+v", d)
	}
	if _, d := e.decide(t, "gate-key-0123456789abcdef", m()); d.Outcome != policy.Deny {
		t.Fatalf("raise didn't persist: %+v", d)
	}
	if !strings.Contains(e.auditW.String(), `"kind":"assignment.class_raised"`) {
		t.Fatal("class raise not audited")
	}
}
