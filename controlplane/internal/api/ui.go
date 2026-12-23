// SPDX-License-Identifier: Apache-2.0

package api

import (
	"embed"
	"net/http"
)

// The M1.2 test console: a static page on the owner API (behind the same
// identity proxy), replaced by Sanctum in M1.4. Same-origin scripts only;
// no inline script; model and web text is rendered as text.
//
//go:embed ui/index.html ui/app.js ui/app.css app/index.html app/app.js app/app.css app/md.js app/sw.js app/manifest.webmanifest app/icon-192.png app/icon-512.png app/apple-touch-icon.png
var uiFiles embed.FS

var uiTypes = map[string]string{"index.html": "text/html; charset=utf-8", "app.js": "text/javascript; charset=utf-8", "app.css": "text/css; charset=utf-8",
	"md.js": "text/javascript; charset=utf-8", "sw.js": "text/javascript; charset=utf-8", "manifest.webmanifest": "application/manifest+json",
	"icon-192.png": "image/png", "icon-512.png": "image/png", "apple-touch-icon.png": "image/png"}

func (s *Service) ownerUI(mux *http.ServeMux) {
	serveFrom := func(dir, name string) http.HandlerFunc {
		return s.owner(func(w http.ResponseWriter, _ *http.Request, _ string) {
			b, err := uiFiles.ReadFile(dir + "/" + name)
			if err != nil {
				fail(w, 404, "not found")
				return
			}
			h := w.Header()
			h.Set("Content-Type", uiTypes[name])
			// manifest-src and worker-src: the installed app and its service
			// worker (ADR-0023 §6), from this origin only.
			h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; manifest-src 'self'; worker-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("Referrer-Policy", "no-referrer")
			h.Set("Cache-Control", "no-store")
			_, _ = w.Write(b)
		})
	}
	serve := func(name string) http.HandlerFunc { return serveFrom("ui", name) }
	// The front door (M1.4, ADR-0007): conversation-first, over this API.
	for _, f := range []string{"app.js", "app.css", "md.js", "sw.js", "manifest.webmanifest", "icon-192.png", "icon-512.png", "apple-touch-icon.png"} {
		mux.HandleFunc("GET /app/"+f, serveFrom("app", f))
	}
	mux.HandleFunc("GET /app/{$}", serveFrom("app", "index.html"))
	mux.HandleFunc("GET /{$}", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		http.Redirect(w, r, "/app/", http.StatusFound)
	}))
	mux.HandleFunc("GET /api/ui/{$}", serve("index.html"))
	mux.HandleFunc("GET /api/ui/app.js", serve("app.js"))
	mux.HandleFunc("GET /api/ui/app.css", serve("app.css"))
	// What the front door shows as the site's health: the admission reading
	// the scheduler and policy decisions use (read-only; no cluster call).
	mux.HandleFunc("GET /api/site/health", s.owner(func(w http.ResponseWriter, _ *http.Request, _ string) {
		out := map[string]any{"state": "unknown"}
		if s.Environment != nil {
			env := s.Environment()
			out["state"] = env.Admission
			if env.MemoryRequestedFrac != nil {
				out["memory_requested_frac"], out["memory_used_frac"], out["metrics_age_seconds"] = *env.MemoryRequestedFrac, *env.MemoryUsedFrac, *env.MetricsAgeSeconds
			}
		}
		writeJSON(w, 200, out)
	}))
	mux.HandleFunc("GET /api/projects", s.owner(func(w http.ResponseWriter, _ *http.Request, _ string) {
		p := s.Policy.Projects()
		if p == nil {
			p = []string{}
		}
		// web: the projects whose conversations may search the web, so the
		// new-conversation form doesn't promise it where the policy refuses.
		web := []string{}
		for _, x := range p {
			if s.webGrant(x, ConversationResponsibility).Search {
				web = append(web, x)
			}
		}
		writeJSON(w, 200, map[string]any{"projects": p, "web": web})
	}))
}
