// SPDX-License-Identifier: Apache-2.0

package registry

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func dig(b []byte) string { s := sha256.Sum256(b); return "sha256:" + hex.EncodeToString(s[:]) }

func TestParseImageID(t *testing.T) {
	cases := map[string]string{
		"docker.io/library/traefik@sha256:" + strings.Repeat("a", 64):       "registry-1.docker.io/library/traefik",
		"docker-pullable://traefik@sha256:" + strings.Repeat("a", 64):       "registry-1.docker.io/library/traefik",
		"ghcr.io/runlevel-six/tomekeeper@sha256:" + strings.Repeat("b", 64): "ghcr.io/runlevel-six/tomekeeper",
		"registry.k8s.io/coredns/coredns@sha256:" + strings.Repeat("c", 64): "registry.k8s.io/coredns/coredns",
		"someorg/someimage@sha256:" + strings.Repeat("d", 64):               "registry-1.docker.io/someorg/someimage",
	}
	for in, want := range cases {
		r, err := ParseImageID(in)
		if err != nil || r.Registry+"/"+r.Repo != want {
			t.Errorf("%s: %+v %v, want %s", in, r, err, want)
		}
	}
	for _, bad := range []string{"traefik:v3", "ghcr.io/x@sha256:short", "evil host/x@sha256:" + strings.Repeat("a", 64)} {
		if _, err := ParseImageID(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestParseDockerConfig(t *testing.T) {
	b := []byte(`{"auths":{"ghcr.io":{"auth":"` + base64.StdEncoding.EncodeToString([]byte("bot:s3cret")) + `"},"https://index.docker.io/v1/":{"username":"u","password":"p"}}}`)
	m, err := ParseDockerConfig(b)
	if err != nil || m["ghcr.io"] != (Basic{"bot", "s3cret"}) || m["registry-1.docker.io"] != (Basic{"u", "p"}) {
		t.Fatalf("%+v %v", m, err)
	}
}

// fakeRegistry serves one image (an index with an amd64 manifest and one
// layer) behind a Bearer challenge, and records what credentials it saw.
type fakeRegistry struct {
	srv        *httptest.Server
	index, man []byte
	layer      []byte
	sawBasic   bool
	corrupt    bool
}

func newFake(t *testing.T) *fakeRegistry {
	f := &fakeRegistry{layer: []byte("layer bytes")}
	f.man, _ = json.Marshal(map[string]any{"layers": []any{map[string]any{"mediaType": "application/vnd.oci.image.layer.v1.tar+gzip", "digest": dig(f.layer), "size": len(f.layer)}}})
	f.index, _ = json.Marshal(map[string]any{"manifests": []any{
		map[string]any{"digest": dig([]byte("arm")), "platform": map[string]any{"os": "linux", "architecture": "arm64"}},
		map[string]any{"digest": dig(f.man), "platform": map[string]any{"os": "linux", "architecture": "amd64"}}}})
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		if _, _, ok := r.BasicAuth(); ok {
			f.sawBasic = true
		}
		if r.URL.Query().Get("scope") != "repository:team/app:pull" {
			t.Errorf("scope %q", r.URL.Query().Get("scope"))
		}
		json.NewEncoder(w).Encode(map[string]string{"token": "T"})
	})
	mux.HandleFunc("/v2/team/app/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer T" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+f.srv.URL+`/token",service="reg"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, dig(f.index)):
			w.Header().Set("Content-Type", mtOCIIndex)
			w.Write(f.index)
		case strings.HasSuffix(r.URL.Path, dig(f.man)):
			w.Header().Set("Content-Type", mtOCIManifest)
			w.Write(f.man)
		case strings.HasSuffix(r.URL.Path, dig(f.layer)):
			if f.corrupt {
				w.Write([]byte("tampered!!!"))
				return
			}
			w.Write(f.layer)
		default:
			http.NotFound(w, r)
		}
	})
	f.srv = httptest.NewTLSServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeRegistry) client(creds map[string]Basic) (*Client, Ref) {
	host := strings.TrimPrefix(f.srv.URL, "https://")
	return &Client{HTTP: f.srv.Client(), Creds: creds, Allowed: map[string]bool{host: true}},
		Ref{Registry: host, Repo: "team/app", Digest: dig(f.index)}
}

func TestLayersAndBlob(t *testing.T) {
	f := newFake(t)
	c, ref := f.client(nil)
	ls, err := c.Layers(t.Context(), ref)
	if err != nil || len(ls) != 1 || ls[0].Digest != dig(f.layer) {
		t.Fatalf("%+v %v", ls, err)
	}
	rc, err := c.Blob(t.Context(), ref, ls[0].Digest)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(rc)
	if err != nil || string(b) != "layer bytes" {
		t.Fatalf("%q %v", b, err)
	}
	if f.sawBasic {
		t.Fatal("sent a credential with none configured")
	}
	f.corrupt = true
	rc, _ = c.Blob(t.Context(), ref, ls[0].Digest)
	if _, err := io.ReadAll(rc); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("tampered blob read without error: %v", err)
	}
}

func TestCredentialOnlyToSameSiteRealm(t *testing.T) {
	f := newFake(t)
	host := strings.TrimPrefix(f.srv.URL, "https://")
	c, ref := f.client(map[string]Basic{host: {"bot", "pw"}})
	if _, err := c.Layers(t.Context(), ref); err != nil {
		t.Fatal(err)
	}
	if !f.sawBasic {
		t.Fatal("credential not sent to the registry's own realm")
	}
	if sameSite("auth.docker.io", "registry-1.docker.io") != true || sameSite("evil.example", "ghcr.io") {
		t.Fatal("sameSite")
	}
}

func TestNotAllowed(t *testing.T) {
	c := &Client{HTTP: http.DefaultClient, Allowed: map[string]bool{}}
	if _, err := c.Layers(t.Context(), Ref{Registry: "oci.example", Repo: "a", Digest: dig(nil)}); !errors.Is(err, ErrNotAllowed) {
		t.Fatal(err)
	}
}
