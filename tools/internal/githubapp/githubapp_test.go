// SPDX-License-Identifier: Apache-2.0

package githubapp

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestInstallationToken(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 4, 19, 0, 0, 0, time.UTC)
	var mints atomic.Int32
	clock := now
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		jwt, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || !validJWT(&key.PublicKey, jwt, clock) {
			http.Error(w, "bad jwt", 401)
			return
		}
		switch {
		case r.Method == "GET" && r.URL.Path == "/app/installations":
			w.Write([]byte(`[{"id":7,"account":{"login":"someone-else"}},{"id":9,"account":{"login":"Runlevel-Six-Builds"}}]`))
		case r.Method == "POST" && r.URL.Path == "/app/installations/9/access_tokens":
			mints.Add(1)
			json.NewEncoder(w).Encode(map[string]any{"token": "ghs_test", "expires_at": now.Add(time.Hour)})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a := &App{ID: 42, Key: key, API: srv.URL, Now: func() time.Time { return clock }}
	for range 2 {
		tok, err := a.InstallationToken(context.Background(), "runlevel-six-builds")
		if err != nil || tok != "ghs_test" {
			t.Fatalf("token %q, %v", tok, err)
		}
	}
	if mints.Load() != 1 {
		t.Errorf("minted %d times, want 1 (cached)", mints.Load())
	}
	clock = now.Add(56 * time.Minute) // within five minutes of expiry: mint again
	if _, err := a.InstallationToken(context.Background(), "runlevel-six-builds"); err != nil {
		t.Fatal(err)
	}
	if mints.Load() != 2 {
		t.Errorf("minted %d times, want 2", mints.Load())
	}
	if _, err := a.InstallationToken(context.Background(), "nobody"); err == nil || !strings.Contains(err.Error(), "no installation") {
		t.Errorf("missing installation: %v", err)
	}
}

func TestParseKey(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	p1 := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	p8 := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	for name, p := range map[string][]byte{"pkcs1": p1, "pkcs8": p8} {
		if k, err := ParseKey(p); err != nil || !k.Equal(key) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := ParseKey([]byte("not pem")); err == nil {
		t.Error("garbage parsed")
	}
}

func validJWT(pub *rsa.PublicKey, jwt string, now time.Time) bool {
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		return false
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig) != nil {
		return false
	}
	body, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var c struct {
		Iat, Exp int64
		Iss      string
	}
	if json.Unmarshal(body, &c) != nil {
		return false
	}
	return c.Iss == "42" && c.Iat <= now.Unix() && c.Exp > now.Unix() && c.Exp-c.Iat <= 600
}
