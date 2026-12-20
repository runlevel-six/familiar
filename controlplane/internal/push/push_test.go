package push

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func testKey(t *testing.T) (*ecdsa.PrivateKey, []byte) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	return k, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
}

func TestValidEndpoint(t *testing.T) {
	for ep, want := range map[string]bool{
		"https://web.push.apple.com/QGuQyavXutnMH":             true,
		"https://fcm.googleapis.com/fcm/send/abc":              true,
		"https://updates.push.services.mozilla.com/wpush/v2/x": true,
		"https://wns2-par02p.notify.windows.com/w/?token=x":    true,
		"http://fcm.googleapis.com/fcm/send/abc":               false, // not https
		"https://fcm.googleapis.com.evil.example/x":            false,
		"https://kubernetes.default.svc/api":                   false, // no requests inside the cluster
		"https://user@fcm.googleapis.com/x":                    false,
	} {
		if ValidEndpoint(ep) != want {
			t.Errorf("%s: %t", ep, !want)
		}
	}
}

// A notice is an empty, VAPID-signed POST; the token is for the endpoint's
// origin and verifies with the public key the browser subscribed with.
func TestSendSignsAnEmptyNotice(t *testing.T) {
	key, pemBytes := testKey(t)
	k, err := LoadKey(pemBytes)
	if err != nil {
		t.Fatal(err)
	}
	var got *http.Request
	var body int64
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, body = r, r.ContentLength
		w.WriteHeader(201)
	}))
	defer srv.Close()
	s := New(k, "https://familiar.example.org")
	s.Client = srv.Client()
	s.Now = func() time.Time { return time.Unix(1_800_000_000, 0) }
	// The test server isn't a push service: an allowed host is pointed at it.
	ep := "https://fcm.googleapis.com/fcm/send/sub-1"
	s.Client.Transport = rewrite{srv.URL, s.Client.Transport}
	if err := s.Send(context.Background(), ep, "normal", "needs-you"); err != nil {
		t.Fatal(err)
	}
	if body != 0 || got.Header.Get("TTL") != "86400" || got.Header.Get("Topic") != "needs-you" {
		t.Fatalf("body %d, headers %v", body, got.Header)
	}
	auth := got.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "vapid t=") || !strings.Contains(auth, ", k="+s.PublicKey()) {
		t.Fatalf("authorization %q", auth)
	}
	tok := strings.TrimPrefix(strings.Split(auth, ",")[0], "vapid t=")
	if !verify(&key.PublicKey, tok) {
		t.Fatal("token doesn't verify")
	}
	claims, _ := base64.RawURLEncoding.DecodeString(strings.Split(tok, ".")[1])
	var c map[string]any
	_ = json.Unmarshal(claims, &c)
	if c["aud"] != "https://fcm.googleapis.com" || c["sub"] != "https://familiar.example.org" || c["exp"].(float64) != 1_800_000_000+12*3600 {
		t.Fatalf("claims %v", c)
	}
	pub, _ := base64.RawURLEncoding.DecodeString(s.PublicKey())
	if len(pub) != 65 || pub[0] != 4 {
		t.Fatalf("public key: %d bytes", len(pub))
	}
}

func TestGone(t *testing.T) {
	_, pemBytes := testKey(t)
	k, _ := LoadKey(pemBytes)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(410) }))
	defer srv.Close()
	s := New(k, "mailto:owner@example.org")
	s.Client = srv.Client()
	s.Client.Transport = rewrite{srv.URL, s.Client.Transport}
	if err := s.Send(context.Background(), "https://web.push.apple.com/x", "normal", ""); err != ErrGone {
		t.Fatalf("410: %v", err)
	}
	if err := s.Send(context.Background(), "https://evil.example/x", "normal", ""); err == nil {
		t.Fatal("sent to a host off the list")
	}
}

// rewrite sends every request to the test server, keeping the path.
type rewrite struct {
	to string
	rt http.RoundTripper
}

func (r rewrite) RoundTrip(req *http.Request) (*http.Response, error) {
	u := *req.URL
	base, _ := http.NewRequest("GET", r.to, nil)
	u.Scheme, u.Host = base.URL.Scheme, base.URL.Host
	req = req.Clone(req.Context())
	req.URL = &u
	return r.rt.RoundTrip(req)
}

func TestLoadKeyRefusesOtherCurves(t *testing.T) {
	k, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	if _, err := LoadKey(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})); err == nil {
		t.Fatal("a P-384 key was accepted")
	}
}

// Red-team 2026-12-20: a push service's redirect is not followed (the
// request, with its VAPID token, stays on the checked endpoint).
func TestNoRedirects(t *testing.T) {
	_, pemBytes := testKey(t)
	k, _ := LoadKey(pemBytes)
	followed := false
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			followed = true
		}
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	s := New(k, "mailto:owner@example.org")
	s.Client.Transport = rewrite{srv.URL, srv.Client().Transport}
	if err := s.Send(context.Background(), "https://web.push.apple.com/x", "normal", ""); err == nil || followed {
		t.Fatalf("redirect: err %v, followed %v", err, followed)
	}
}
