// SPDX-License-Identifier: Apache-2.0

package api

import (
	"strings"
	"testing"
)

func TestTestConsole(t *testing.T) {
	e := newEnv(t)
	for _, path := range []string{"/api/ui/", "/api/ui/app.js", "/api/ui/app.css"} {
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
	js, _ := uiFiles.ReadFile("ui/app.js")
	html, _ := uiFiles.ReadFile("ui/index.html")
	for _, bad := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval(", "new Function"} {
		if strings.Contains(string(js), bad) {
			t.Errorf("app.js uses %s: model and web text must only ever be text", bad)
		}
	}
	if strings.Contains(string(html), "<script>") || strings.Contains(string(html), "style=") || strings.Contains(string(html), "onclick=") {
		t.Error("inline script or style in index.html (the CSP forbids it)")
	}
	code, b := e.do(e.owner, req{"GET", "/api/projects", "", map[string]string{"Remote-User": "owner1"}})
	if code != 200 || len(b["projects"].([]any)) == 0 {
		t.Fatalf("projects: %d %v", code, b)
	}
}
