// SPDX-License-Identifier: Apache-2.0

package api

import (
	"strings"
	"testing"
)

func TestTestConsole(t *testing.T) {
	e := newEnv(t)
	for _, path := range []string{"/api/ui/", "/api/ui/app.js", "/api/ui/app.css", "/app/", "/app/app.js", "/app/app.css", "/app/md.js"} {
		rr := e.raw(e.owner, "GET", path, "", map[string]string{"Remote-User": "owner1"})
		csp := rr.Header().Get("Content-Security-Policy")
		if rr.Code != 200 || !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "script-src 'self'") ||
			strings.Contains(csp, "unsafe") || rr.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("%s: %d %v", path, rr.Code, rr.Header())
		}
		for user, want := range map[string]int{"": 401, "mallory": 403} {
			h := map[string]string{}
			if user != "" {
				h["Remote-User"] = user
			}
			if rr := e.raw(e.owner, "GET", path, "", h); rr.Code != want {
				t.Errorf("%s as %q: %d", path, user, rr.Code)
			}
		}
	}
	for _, f := range []string{"ui/app.js", "app/app.js", "app/md.js"} {
		js, _ := uiFiles.ReadFile(f)
		for _, bad := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval(", "new Function", "setAttribute(\"style", "javascript:"} {
			if strings.Contains(string(js), bad) {
				t.Errorf("%s uses %s: model and web text must only ever be text", f, bad)
			}
		}
	}
	for _, f := range []string{"ui/index.html", "app/index.html"} {
		html, _ := uiFiles.ReadFile(f)
		if strings.Contains(string(html), "<script>") || strings.Contains(string(html), "style=") || strings.Contains(string(html), "onclick=") {
			t.Errorf("inline script or style in %s (the CSP forbids it)", f)
		}
	}
	if rr := e.raw(e.owner, "GET", "/", "", map[string]string{"Remote-User": "owner1"}); rr.Code != 302 || rr.Header().Get("Location") != "/app/" {
		t.Errorf("/: %d %v", rr.Code, rr.Header())
	}
	code, b := e.do(e.owner, req{"GET", "/api/projects", "", map[string]string{"Remote-User": "owner1"}})
	if code != 200 || len(b["projects"].([]any)) == 0 {
		t.Fatalf("projects: %d %v", code, b)
	}
}

// The front door hides parts with the hidden attribute; a display rule must
// not show them anyway (found in a screenshot: the budget bar and the
// conversation header showed with no conversation open).
func TestFrontDoorHiddenWins(t *testing.T) {
	css, err := uiFiles.ReadFile("app/app.css")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(css), "[hidden] { display: none !important; }") {
		t.Fatal("app.css must make [hidden] win over its display rules")
	}
}

// The front door's health card reads the admission state; owner only.
func TestSiteHealth(t *testing.T) {
	e := newEnv(t)
	rr := e.raw(e.owner, "GET", "/api/site/health", "", map[string]string{"Remote-User": "owner1"})
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), `"state"`) {
		t.Fatalf("health: %d %s", rr.Code, rr.Body.String())
	}
	if rr := e.raw(e.owner, "GET", "/api/site/health", "", map[string]string{"Remote-User": "mallory"}); rr.Code != 403 {
		t.Fatalf("non-owner: %d", rr.Code)
	}
}
