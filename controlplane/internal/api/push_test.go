package api

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/controller"
	"github.com/runlevel-six/familiar/controlplane/internal/push"
)

// toServer sends every request to a test server, keeping the path.
type toServer struct {
	srv *httptest.Server
}

func (t toServer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host = "https", t.srv.Listener.Addr().String()
	return t.srv.Client().Transport.RoundTrip(r)
}

// ADR-0023 §6: the owner turns notices on per device; a notice goes out once
// for something new that needs them, carrying nothing; the device asks what
// to show, and gets counts only; a device the push service forgot is dropped.
func TestPhoneNotices(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if c, _ := e.do(e.owner, req{"GET", "/api/push/key", "", e.ownerHdr()}); c != 501 {
		t.Fatalf("no key: %d", c)
	}
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	key, _ := push.LoadKey(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	var mu sync.Mutex
	got := map[string]int{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got[r.URL.Path]++
		mu.Unlock()
		if r.ContentLength != 0 {
			t.Error("a notice carried content")
		}
		if r.URL.Path == "/wpush/gone" {
			w.WriteHeader(410)
			return
		}
		w.WriteHeader(201)
	}))
	defer srv.Close()
	e.svc.Push = push.New(key, "https://familiar.example.org")
	e.svc.Push.Client.Transport = toServer{srv}

	if c, out := e.do(e.owner, req{"GET", "/api/push/key", "", e.ownerHdr()}); c != 200 || out["key"] != e.svc.Push.PublicKey() {
		t.Fatalf("key: %d %v", c, out)
	}
	sub := func(ep string) int {
		c, _ := e.do(e.owner, req{"POST", "/api/push/subscribe", `{"endpoint":"` + ep + `","label":"Android (app)"}`, e.ownerHdr()})
		return c
	}
	if c := sub("https://evil.example/x"); c != 400 {
		t.Fatalf("an endpoint off the list: %d", c)
	}
	if sub("https://updates.push.services.mozilla.com/wpush/ok") != 204 || sub("https://updates.push.services.mozilla.com/wpush/gone") != 204 {
		t.Fatal("subscribe")
	}
	// The first tick records what's there; then a refused build is news.
	if err := e.svc.PushTick(ctx); err != nil {
		t.Fatal(err)
	}
	s := controller.Spec{ID: "b1", Origin: "owner:jase", MaxAttempts: 3, Deadline: time.Hour, BudgetUSD: 1,
		Build: &controller.BuildSpec{Repo: "app-a", BaseBranch: "main", Criteria: "x", Verify: []string{"true"}}}
	if err := e.svc.Ctl.Submit(ctx, s); err != nil {
		t.Fatal(err)
	}
	_, _ = e.svc.Ctl.Tick(ctx, func(string, bool) (bool, time.Duration, string) { return true, 0, "" })
	if err := e.svc.Ctl.StartFailed(ctx, "b1", "pod: create pod: status 422: denied"); err != nil {
		t.Fatal(err)
	}
	_ = e.svc.PushTick(ctx) // the gone device answers 410
	if got["/wpush/ok"] != 1 || got["/wpush/gone"] != 1 {
		t.Fatalf("sent: %v", got)
	}
	if subs, _ := e.svc.Ctl.PushSubscriptions(ctx); len(subs) != 1 {
		t.Fatalf("the gone device stayed: %v", subs)
	}
	_ = e.svc.PushTick(ctx)
	if got["/wpush/ok"] != 1 {
		t.Fatalf("sent again: %v", got)
	}
	if c, out := e.do(e.owner, req{"GET", "/api/push/latest", "", e.ownerHdr()}); c != 200 || out["title"] != "GIDEON needs you" || out["body"] != "1 thing waits for you." {
		t.Fatalf("latest: %d %v", c, out)
	}
}
