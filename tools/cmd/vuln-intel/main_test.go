// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/runlevel-six/familiar/tools/internal/kube"
)

// A feed may redirect within its own host (EPSS's "current" file does),
// never to another host: egress stays within the allowlisted names, and a
// redirect elsewhere is an error, not a silent change of source.
func TestFetchRedirects(t *testing.T) {
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "elsewhere") }))
	defer other.Close()
	feed := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/current":
			http.Redirect(w, r, "dated", http.StatusFound)
		case "/dated":
			io.WriteString(w, "data")
		case "/away":
			http.Redirect(w, r, other.URL+"/x", http.StatusFound)
		case "/big":
			w.Header().Set("Content-Length", "1000")
			w.Write(make([]byte, 1000))
		}
	}))
	defer feed.Close()
	hc := feedClient()
	hc.Transport = feed.Client().Transport // trust the test certificate (both servers share it)

	body, err := fetch(context.Background(), hc, feed.URL+"/current", 100)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(body); string(b) != "data" {
		t.Errorf("same-host redirect: %q", b)
	}
	if _, err := fetch(context.Background(), hc, feed.URL+"/away", 100); err == nil || !strings.Contains(err.Error(), "another host") {
		t.Errorf("cross-host redirect: err = %v", err)
	}
	if _, err := fetch(context.Background(), hc, feed.URL+"/big", 100); err == nil || !strings.Contains(err.Error(), "over the") {
		t.Errorf("oversize: err = %v", err)
	}
}

// The write is one merge patch of one key on one named ConfigMap.
func TestPatchConfigMap(t *testing.T) {
	var method, path, ctype string
	var body map[string]map[string]string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path, ctype = r.Method, r.URL.Path, r.Header.Get("Content-Type")
		json.NewDecoder(r.Body).Decode(&body)
		io.WriteString(w, `{}`)
	}))
	defer api.Close()
	k, _ := kube.DevProxy(api.URL)
	if err := patchConfigMap(context.Background(), k, "trivy-system", "vuln-intel", []byte(`{"format":1}`)); err != nil {
		t.Fatal(err)
	}
	if method != http.MethodPatch || path != "/api/v1/namespaces/trivy-system/configmaps/vuln-intel" || ctype != "application/merge-patch+json" {
		t.Errorf("request: %s %s %s", method, path, ctype)
	}
	if len(body) != 1 || len(body["data"]) != 1 || body["data"]["intel.json"] != `{"format":1}` {
		t.Errorf("body: %v", body)
	}
}
