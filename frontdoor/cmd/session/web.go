// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

//go:embed static templates
var assets embed.FS

var (
	itemRe = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}-[a-z0-9][a-z0-9-]{0,59}$`)
	slugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,59}$`)

	icons = map[string]string{"/favicon.ico": "icon-32.png", "/apple-touch-icon.png": "icon-180.png", "/apple-touch-icon-precomposed.png": "icon-180.png"}

	leadingDateRe = regexp.MustCompile(`^([0-9]{4}-[0-9]{2}-[0-9]{2}-?)+`)
)

// web is sanctum, the owner's side: behind Traefik with Authelia's
// two-factor rule, which sets Remote-User. Every request must carry the
// owner's user; every POST must come from this site (Origin) and carry a
// CSRF token bound to the user and the session.
type web struct {
	m        *manager
	g        *gitea
	wr       *webRead // web-read's owner API; nil: no research sessions
	deny     denylist // checks a research question before it becomes brief.md
	owner    string
	origin   string // scheme://host of the public URL
	csrfKey  []byte
	projects []string
	log      *slog.Logger
	tmpl     *template.Template
	keep     time.Duration

	// A second submit of the same form (a double tap, a resend) must not act
	// twice: starts are keyed by a one-time token in the form, merges run
	// one at a time per session.
	mu      sync.Mutex
	started map[string]string // start form token -> the session it made
	merging map[string]*sync.Mutex
	resumed map[string]time.Time // session -> when Continue last sent its message
}

func (wb *web) handler() http.Handler {
	mux := http.NewServeMux()
	static, _ := fs.Sub(assets, "static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServer(http.FS(static))))
	mux.HandleFunc("GET /{$}", wb.home)
	mux.HandleFunc("GET /items", wb.items)
	mux.HandleFunc("GET /phases", wb.phases)
	mux.HandleFunc("POST /start", wb.start)
	mux.HandleFunc("GET /s/{id}", wb.session)
	mux.HandleFunc("GET /s/{id}/events", wb.events)
	mux.HandleFunc("GET /s/{id}/state", wb.stateJSON)
	mux.HandleFunc("POST /s/{id}/prompt", wb.prompt)
	mux.HandleFunc("GET /s/{id}/img/{name}", wb.image)
	mux.HandleFunc("POST /s/{id}/answer", wb.answer)
	mux.HandleFunc("POST /s/{id}/cancel", wb.cancel)
	mux.HandleFunc("GET /s/{id}/gate", wb.gatePage)
	mux.HandleFunc("GET /s/{id}/docs", wb.docs)
	mux.HandleFunc("GET /s/{id}/docs/{path...}", wb.doc)
	mux.HandleFunc("POST /s/{id}/merge", wb.merge)
	mux.HandleFunc("POST /s/{id}/promote", wb.promote)
	mux.HandleFunc("POST /s/{id}/end", wb.end)
	mux.HandleFunc("GET /s/{id}/sites", wb.sites)
	mux.HandleFunc("POST /s/{id}/site", wb.decideSite)
	mux.HandleFunc("POST /s/{id}/sites/continue", wb.continueSites)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		if r.URL.Path == "/healthz" { // the kubelet's; answered before the owner check, reveals nothing
			_, _ = w.Write([]byte("ok\n"))
			return
		}
		// Icons: Authelia lets icon paths through without a sign-in (its global
		// icon rule), so browsers and home screens fetch them with no
		// Remote-User. Static images; nothing else is served that way.
		if f, ok := icons[r.URL.Path]; ok && r.Method == http.MethodGet {
			b, err := assets.ReadFile("static/" + f)
			if err == nil {
				h.Set("Content-Type", "image/png")
				h.Set("Cache-Control", "public, max-age=86400")
				_, _ = w.Write(b)
				return
			}
		}
		if user := r.Header.Get("Remote-User"); wb.owner == "" || user != wb.owner {
			wb.log.Warn("refused", "path", r.URL.Path, "user", user, "remote", r.RemoteAddr)
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if r.Method == http.MethodPost {
			if o := r.Header.Get("Origin"); o == "" || o != wb.origin {
				http.Error(w, "cross-origin request refused", http.StatusForbidden)
				return
			}
			limit := int64(64 << 10)
			multi := strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data")
			if multi && strings.HasSuffix(r.URL.Path, "/prompt") { // a message with images (D70)
				limit = maxPromptBody
			}
			if strings.HasSuffix(r.URL.Path, "/promote") { // a document, form-encoded
				limit = 4 * maxDocBytes
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
			var err error
			if multi {
				// All in memory: the root filesystem is read-only and has no
				// /tmp; the body is already capped above.
				err = r.ParseMultipartForm(limit + 1<<20)
			} else {
				err = r.ParseForm()
			}
			if err != nil {
				http.Error(w, "bad form, or too large", http.StatusBadRequest)
				return
			}
			scope := r.PathValue("id")
			if scope == "" {
				scope = strings.TrimPrefix(r.URL.Path, "/")
			}
			if strings.HasPrefix(r.URL.Path, "/s/") {
				scope = strings.SplitN(strings.TrimPrefix(r.URL.Path, "/s/"), "/", 2)[0]
			}
			if !hmac.Equal([]byte(r.PostForm.Get("csrf")), []byte(wb.csrf(r.Header.Get("Remote-User"), scope))) {
				http.Error(w, "stale form: reload the page", http.StatusForbidden)
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}

func (wb *web) csrf(user, scope string) string {
	m := hmac.New(sha256.New, wb.csrfKey)
	m.Write([]byte(user + "\x00" + scope))
	return hex.EncodeToString(m.Sum(nil))
}

func (wb *web) render(w http.ResponseWriter, name string, data map[string]any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := wb.tmpl.ExecuteTemplate(w, name, data); err != nil {
		wb.log.Error("template", "name", name, "err", err)
	}
}

func (wb *web) fail(w http.ResponseWriter, r *http.Request, code int, msg string) {
	if r.Method == http.MethodPost { // what the owner tried and why it was refused
		wb.log.Info("refused", "path", r.URL.Path, "status", code, "reason", msg)
	}
	if r.Header.Get("Accept") == "application/json" || r.Header.Get("X-Requested-With") == "fetch" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
		return
	}
	w.WriteHeader(code)
	wb.render(w, "error.html", map[string]any{"Message": msg})
}

func (wb *web) done(w http.ResponseWriter, r *http.Request, to string) {
	if r.Header.Get("X-Requested-With") == "fetch" {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}` + "\n"))
		return
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

type row struct {
	*meta
	State sessionState
}

func (wb *web) home(w http.ResponseWriter, r *http.Request) {
	all, err := wb.m.st.list()
	if err != nil {
		wb.fail(w, r, 500, err.Error())
		return
	}
	var open, ended []row
	for _, m := range all {
		if m.Ended {
			ended = append(ended, row{m, sessionState{}})
		} else {
			open = append(open, row{m, wb.m.state(m.ID)})
		}
	}
	wb.render(w, "home.html", map[string]any{"Open": open, "Ended": ended, "Projects": wb.projects, "Research": wb.wr != nil,
		"CSRF": wb.csrf(wb.owner, "start"), "Token": newSecret()[:24], "Today": time.Now().UTC().Format("2006-01-02"), "KeepDays": int(wb.keep.Hours() / 24)})
}

func (wb *web) items(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("project")
	if !slices.Contains(wb.projects, p) {
		wb.fail(w, r, 404, "no such project")
		return
	}
	items, err := wb.g.items(r.Context(), p)
	if err != nil {
		wb.fail(w, r, 502, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
}

func (wb *web) start(w http.ResponseWriter, r *http.Request) {
	f := r.PostForm
	token := f.Get("token")
	if token != "" {
		wb.mu.Lock()
		if id, ok := wb.started[token]; ok {
			wb.mu.Unlock()
			http.Redirect(w, r, "/s/"+id, http.StatusSeeOther) // the same form again
			return
		}
		wb.mu.Unlock()
	}
	project, phase := f.Get("project"), f.Get("phase")
	item := f.Get("item")
	if item == "" || item == "new" {
		slug := strings.Trim(strings.ToLower(strings.TrimSpace(f.Get("slug"))), "-")
		// The date is added here: a name typed with one gets it only once.
		slug = strings.Trim(leadingDateRe.ReplaceAllString(slug, ""), "-")
		if !slugRe.MatchString(slug) {
			wb.fail(w, r, 400, "a new item needs a short name: lower-case letters, digits and hyphens")
			return
		}
		item = time.Now().UTC().Format("2006-01-02") + "-" + slug
	}
	switch {
	case !slices.Contains(wb.projects, project):
		wb.fail(w, r, 400, "pick a project")
		return
	case !itemRe.MatchString(item):
		wb.fail(w, r, 400, "bad item")
		return
	case profilePorts[phase] == "": // chosen explicitly, never defaulted (D58)
		wb.fail(w, r, 400, "pick a phase")
		return
	}
	// Each phase needs its inputs first (D58): design starts from an item
	// that has an item.md on main, research from one with a brief.md on main
	// (the question, written shareable by a plan session), so a new item
	// starts with plan.
	need := map[string]string{
		"design":   "design needs the item's item.md on main: start with a plan session and merge its gate",
		"research": "research needs a question: type one in the research question box (it becomes the item's brief.md), or have a plan session write brief.md",
	}
	if webProfiles[phase] && wb.wr == nil {
		wb.fail(w, r, 400, phase+" sessions aren't set up on this service (no web-read owner API)")
		return
	}
	// A research question typed here becomes the item's brief.md on main
	// first (M3 step 4), so research needs no plan session to start.
	question := strings.TrimSpace(f.Get("question"))
	user := r.Header.Get("Remote-User")
	if question != "" {
		if phase != "research" {
			wb.fail(w, r, 400, "a question is for research sessions; leave it empty for "+phase)
			return
		}
		if err := wb.writeBrief(r.Context(), project, item, question, user); err != nil {
			wb.fail(w, r, 400, err.Error())
			return
		}
	}
	if msg, ok := need[phase]; ok {
		file := map[string]string{"design": "item.md", "research": "brief.md"}[phase]
		ok, err := wb.g.hasFile(r.Context(), project, "items/"+item+"/"+file)
		switch {
		case err != nil:
			wb.fail(w, r, 502, err.Error())
			return
		case !ok:
			wb.fail(w, r, 400, msg)
			return
		}
	}
	now := time.Now()
	md := &meta{ID: newID(now), Project: project, Item: item, Phase: phase, Created: now, Activity: now, ClientToken: newSecret()}
	if token != "" {
		wb.mu.Lock()
		if id, ok := wb.started[token]; ok { // lost a race with the same form
			wb.mu.Unlock()
			http.Redirect(w, r, "/s/"+id, http.StatusSeeOther)
			return
		}
		if wb.started == nil || len(wb.started) > 1000 {
			wb.started = map[string]string{}
		}
		wb.started[token] = md.ID
		wb.mu.Unlock()
	}
	if err := wb.m.st.create(md); err != nil {
		wb.fail(w, r, 500, err.Error())
		return
	}
	first := strings.TrimSpace(f.Get("message"))
	if first == "" && question != "" {
		first = "Research the question in brief.md: search, ask me for the sites you need, and write a cited report to research/."
	}
	wb.m.note(md.ID, "created", fmt.Sprintf("%s session on %s, item %s, started by %s", phase, project, item, user))
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		var err error
		if first != "" {
			err = wb.m.prompt(ctx, md.ID, user, first, nil)
		} else {
			err = wb.m.attach(ctx, md.ID)
		}
		if err != nil {
			wb.m.note(md.ID, "error", err.Error())
		}
	}()
	http.Redirect(w, r, "/s/"+md.ID, http.StatusSeeOther)
}

func (wb *web) get(w http.ResponseWriter, r *http.Request) *meta {
	md, err := wb.m.st.get(r.PathValue("id"))
	if err != nil {
		wb.fail(w, r, 404, "no such session")
		return nil
	}
	return md
}

func (wb *web) session(w http.ResponseWriter, r *http.Request) {
	md := wb.get(w, r)
	if md == nil {
		return
	}
	wb.render(w, "session.html", map[string]any{"S": md, "State": wb.m.state(md.ID), "CSRF": wb.csrf(wb.owner, md.ID), "Web": webProfiles[md.Phase] && wb.wr != nil})
}

func (wb *web) stateJSON(w http.ResponseWriter, r *http.Request) {
	md := wb.get(w, r)
	if md == nil {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"state": wb.m.state(md.ID), "ended": md.Ended})
}

// events streams the transcript (server-sent events): what's stored from
// Last-Event-ID (or ?from=) on, then each new line as it comes.
func (wb *web) events(w http.ResponseWriter, r *http.Request) {
	md := wb.get(w, r)
	if md == nil {
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", 500)
		return
	}
	from := 0
	if v := r.Header.Get("Last-Event-ID"); v != "" {
		from, _ = strconv.Atoi(v)
		from++
	} else if v := r.URL.Query().Get("from"); v != "" {
		from, _ = strconv.Atoi(v)
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	ch, unsub := wb.m.subscribe(md.ID)
	defer unsub()
	send := func() bool {
		ok := true
		_ = wb.m.st.events(md.ID, from, func(i int, line []byte) {
			if !ok {
				return
			}
			if _, err := fmt.Fprintf(w, "id: %d\ndata: %s\n\n", i, line); err != nil {
				ok = false
			}
			from = i + 1
		})
		fl.Flush()
		return ok
	}
	if !send() {
		return
	}
	tick := time.NewTicker(25 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ch:
			if !send() {
				return
			}
		case <-tick.C: // keep proxies from closing an idle stream
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			fl.Flush()
		}
	}
}

func (wb *web) prompt(w http.ResponseWriter, r *http.Request) {
	md := wb.get(w, r)
	if md == nil {
		return
	}
	text := strings.TrimSpace(r.PostForm.Get("text"))
	var images []upload
	if r.MultipartForm != nil && len(r.MultipartForm.File["images"]) > 0 {
		var err error
		if images, err = processImages(r.MultipartForm.File["images"]); err != nil {
			wb.fail(w, r, 400, err.Error())
			return
		}
	}
	if text == "" && len(images) == 0 {
		wb.fail(w, r, 400, "write something first")
		return
	}
	if err := wb.m.st.saveImages(md.ID, images); err != nil {
		wb.fail(w, r, 500, err.Error())
		return
	}
	if st := wb.m.state(md.ID); st.Turn {
		wb.fail(w, r, 409, "a turn is already running; wait for it, or cancel it")
		return
	}
	user := r.Header.Get("Remote-User")
	go func() { // starting a pod can take a while; the page follows the transcript
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		if err := wb.m.prompt(ctx, md.ID, user, text, images); err != nil {
			wb.m.note(md.ID, "error", err.Error())
		}
	}()
	wb.done(w, r, "/s/"+md.ID)
}

func (wb *web) answer(w http.ResponseWriter, r *http.Request) {
	md := wb.get(w, r)
	if md == nil {
		return
	}
	if err := wb.m.answer(md.ID, r.Header.Get("Remote-User"), r.PostForm.Get("req"), r.PostForm.Get("option")); err != nil {
		wb.fail(w, r, 409, err.Error())
		return
	}
	wb.done(w, r, "/s/"+md.ID)
}

func (wb *web) cancel(w http.ResponseWriter, r *http.Request) {
	md := wb.get(w, r)
	if md == nil {
		return
	}
	if err := wb.m.cancel(md.ID); err != nil {
		wb.fail(w, r, 409, err.Error())
		return
	}
	wb.done(w, r, "/s/"+md.ID)
}

func (wb *web) end(w http.ResponseWriter, r *http.Request) {
	md := wb.get(w, r)
	if md == nil {
		return
	}
	if md.Ended { // a second submit
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if err := wb.m.end(r.Context(), md.ID, r.Header.Get("Remote-User")); err != nil {
		wb.fail(w, r, 500, err.Error())
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

type diffLine struct {
	Class string
	Text  string
}

// gatePage shows the session's gate whole: every line of the diff.
func (wb *web) gatePage(w http.ResponseWriter, r *http.Request) {
	md := wb.get(w, r)
	if md == nil {
		return
	}
	pr, err := wb.g.gate(r.Context(), md.Project, "session/"+md.ID)
	if err != nil {
		wb.fail(w, r, 502, err.Error())
		return
	}
	data := map[string]any{"S": md, "PR": pr, "CSRF": wb.csrf(wb.owner, md.ID)}
	if pr != nil {
		d, err := wb.g.diff(r.Context(), md.Project, pr.Number)
		if err != nil {
			wb.fail(w, r, 502, err.Error())
			return
		}
		var lines []diffLine
		for _, l := range strings.Split(strings.TrimRight(d, "\n"), "\n") {
			c := ""
			switch {
			case strings.HasPrefix(l, "diff --git"), strings.HasPrefix(l, "+++"), strings.HasPrefix(l, "---"):
				c = "file"
			case strings.HasPrefix(l, "@@"):
				c = "hunk"
			case strings.HasPrefix(l, "+"):
				c = "add"
			case strings.HasPrefix(l, "-"):
				c = "del"
			}
			lines = append(lines, diffLine{c, l})
		}
		data["Diff"] = lines
	}
	wb.render(w, "gate.html", data)
}

func (wb *web) merge(w http.ResponseWriter, r *http.Request) {
	md := wb.get(w, r)
	if md == nil {
		return
	}
	n, _ := strconv.Atoi(r.PostForm.Get("number"))
	head := r.PostForm.Get("head")
	wb.mu.Lock()
	if wb.merging == nil {
		wb.merging = map[string]*sync.Mutex{}
	}
	lock := wb.merging[md.ID]
	if lock == nil {
		lock = &sync.Mutex{}
		wb.merging[md.ID] = lock
	}
	wb.mu.Unlock()
	lock.Lock()
	defer lock.Unlock()
	pr, err := wb.g.gate(r.Context(), md.Project, "session/"+md.ID)
	if err == nil && pr != nil && pr.Number == n && pr.Merged && pr.Head.SHA == head {
		http.Redirect(w, r, "/s/"+md.ID+"/gate", http.StatusSeeOther) // already merged, as reviewed: a second submit
		return
	}
	switch {
	case err != nil:
		wb.fail(w, r, 502, err.Error())
		return
	case pr == nil || pr.Number != n || pr.State != "open":
		wb.fail(w, r, 409, "that gate isn't open any more")
		return
	case pr.Head.SHA != head:
		wb.fail(w, r, 409, "the session wrote more since you looked; review the gate again")
		return
	}
	user := r.Header.Get("Remote-User")
	if err := wb.g.merge(r.Context(), md.Project, n, head, user, md.ID); err != nil {
		// Gitea answers 500 "already merged" if another request won: check.
		if pr2, err2 := wb.g.gate(r.Context(), md.Project, "session/"+md.ID); err2 == nil && pr2 != nil && pr2.Merged && pr2.Head.SHA == head {
			http.Redirect(w, r, "/s/"+md.ID+"/gate", http.StatusSeeOther)
			return
		}
		wb.fail(w, r, 502, "merge refused: "+err.Error())
		return
	}
	wb.m.note(md.ID, "merged", fmt.Sprintf("gate #%d merged by %s", n, user))
	http.Redirect(w, r, "/s/"+md.ID+"/gate", http.StatusSeeOther)
}

// image serves one of a session's attached images, to the owner only.
func (wb *web) image(w http.ResponseWriter, r *http.Request) {
	md := wb.get(w, r)
	if md == nil {
		return
	}
	b, err := wb.m.st.image(md.ID, r.PathValue("name"))
	if err != nil {
		wb.fail(w, r, 404, "no such image")
		return
	}
	ct := "image/png"
	if strings.HasSuffix(r.PathValue("name"), ".jpg") {
		ct = "image/jpeg"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "private, max-age=3600")
	_, _ = w.Write(b)
}

// docSegRe: one path segment of an item document (no dot-files, no "..").
var docSegRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

type docFile struct {
	Path string // relative to the item
	Size int64
}

// docs lists the item's documents on main: its files and those one
// directory down (design/, handoffs/, promoted/, research/, eval/).
func (wb *web) docs(w http.ResponseWriter, r *http.Request) {
	md := wb.get(w, r)
	if md == nil {
		return
	}
	base := "items/" + md.Item
	top, err := wb.g.list(r.Context(), md.Project, base)
	if err != nil {
		wb.fail(w, r, 502, err.Error())
		return
	}
	var files []docFile
	for _, e := range top {
		switch e.Type {
		case "file":
			files = append(files, docFile{e.Name, e.Size})
		case "dir":
			sub, err := wb.g.list(r.Context(), md.Project, base+"/"+e.Name)
			if err != nil {
				wb.fail(w, r, 502, err.Error())
				return
			}
			for _, f := range sub {
				if f.Type == "file" {
					files = append(files, docFile{e.Name + "/" + f.Name, f.Size})
				}
			}
		}
	}
	wb.render(w, "docs.html", map[string]any{"S": md, "Files": files})
}

// doc shows one document of the item, as on main. Markdown is rendered in
// the browser by md.js (as text, never markup); anything else as text.
func (wb *web) doc(w http.ResponseWriter, r *http.Request) {
	md := wb.get(w, r)
	if md == nil {
		return
	}
	p := r.PathValue("path")
	parts := strings.Split(p, "/")
	if len(parts) > 2 {
		wb.fail(w, r, 404, "no such document")
		return
	}
	for _, seg := range parts {
		if !docSegRe.MatchString(seg) {
			wb.fail(w, r, 404, "no such document")
			return
		}
	}
	b, err := wb.g.raw(r.Context(), md.Project, "items/"+md.Item+"/"+p)
	var ge *giteaError
	if errors.As(err, &ge) && ge.Status == http.StatusNotFound {
		wb.fail(w, r, 404, "no such document on main")
		return
	}
	if err != nil {
		wb.fail(w, r, 502, err.Error())
		return
	}
	data := map[string]any{"S": md, "Path": p, "Text": string(b), "Markdown": strings.HasSuffix(p, ".md")}
	if len(parts) == 2 && parts[0] == "research" && strings.HasSuffix(p, ".md") { // Promote (M3 step 4)
		c, err := wb.g.lastCommit(r.Context(), md.Project, "items/"+md.Item+"/"+p)
		if err == nil && c != "" {
			data["Promote"] = true
			data["Commit"] = c
			data["CSRF"] = wb.csrf(wb.owner, md.ID)
			data["Name"] = strings.TrimSuffix(strings.TrimPrefix(parts[1], "handoff-"), ".md")
		}
	}
	wb.render(w, "doc.html", data)
}

// ---------- site requests (milestone 3) ----------

// sites lists a web session's pending site requests, and the approvals in
// force that its item can use, for the cards in its page.
func (wb *web) sites(w http.ResponseWriter, r *http.Request) {
	md := wb.get(w, r)
	if md == nil {
		return
	}
	if !webProfiles[md.Phase] || wb.wr == nil {
		wb.fail(w, r, 404, "this session doesn't reach the web")
		return
	}
	st, err := wb.wr.state(r.Context(), md.ID)
	if err != nil {
		wb.fail(w, r, 502, err.Error())
		return
	}
	pending := []siteRequest{}
	for _, p := range st.Pending {
		if p.Session == md.ID {
			pending = append(pending, p)
		}
	}
	approved := []siteApproval{}
	for _, a := range st.Approvals {
		if a.Kind == "site" && (a.Scope != "item" || (a.Project == md.Project && a.Item == md.Item)) {
			approved = append(approved, a)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"pending": pending, "approved": approved, "standing": st.Standing,
		"decided": wb.siteResults(md.ID)})
}

// decideSite approves or declines one of this session's site requests, as
// the signed-in owner. Only a request this session made is decided here.
func (wb *web) decideSite(w http.ResponseWriter, r *http.Request) {
	md := wb.get(w, r)
	if md == nil {
		return
	}
	if !webProfiles[md.Phase] || wb.wr == nil {
		wb.fail(w, r, 404, "this session doesn't reach the web")
		return
	}
	f := r.PostForm
	id, decision, scope := f.Get("req"), f.Get("decision"), f.Get("scope")
	days := 0
	switch {
	case decision == "decline":
		scope = ""
	case decision != "approve":
		wb.fail(w, r, 400, "approve or decline")
		return
	case scope == "days":
		n, err := strconv.Atoi(f.Get("days"))
		if err != nil || n < 1 || n > 90 {
			wb.fail(w, r, 400, "days: 1 to 90")
			return
		}
		days = n
	case scope != "day" && scope != "item":
		wb.fail(w, r, 400, "scope: 24 hours, this item, or a number of days")
		return
	}
	st, err := wb.wr.state(r.Context(), md.ID)
	if err != nil {
		wb.fail(w, r, 502, err.Error())
		return
	}
	var req *siteRequest
	for i := range st.Pending {
		if st.Pending[i].ID == id && st.Pending[i].Session == md.ID {
			req = &st.Pending[i]
		}
	}
	if req == nil {
		wb.fail(w, r, 409, "that request isn't waiting any more (decided, or lapsed after 24 hours)")
		return
	}
	user := r.Header.Get("Remote-User")
	if err := wb.wr.decide(r.Context(), id, decision, scope, days, user); err != nil {
		wb.fail(w, r, 409, err.Error())
		return
	}
	how := map[string]string{"day": "for 24 hours", "item": "for this item", "days": fmt.Sprintf("for %d days", days)}[scope]
	verb := "approved " + how
	if decision == "decline" {
		verb = "declined"
	}
	wb.m.record(md.ID, msg{JSONRPC: "2.0", Method: "_sanctum/notice", Params: mustJSON(map[string]string{
		"kind": "site", "message": fmt.Sprintf("site %s %s by %s", req.Target, verb, user), "target": req.Target, "result": verb})})
	wb.done(w, r, "/s/"+md.ID)
}

// siteResults lists the site decisions made since the owner's last message
// to the session, from its transcript ("docs.cilium.io: approved for 24
// hours"), for Continue.
func (wb *web) siteResults(id string) []string {
	out := []string{}
	_ = wb.m.st.events(id, 0, func(_ int, line []byte) {
		var m struct {
			Method string `json:"method"`
			Params struct {
				Kind   string `json:"kind"`
				Target string `json:"target"`
				Result string `json:"result"`
			} `json:"params"`
		}
		if json.Unmarshal(line, &m) != nil {
			return
		}
		switch {
		case m.Method == "_sanctum/prompt":
			out = []string{}
		case m.Method == "_sanctum/notice" && m.Params.Kind == "site" && m.Params.Target != "":
			out = append(out, m.Params.Target+": "+m.Params.Result)
		}
	})
	return out
}

// continueSites tells the session its site requests were answered, once
// none is waiting, so the owner doesn't have to type it: the decisions go
// in a message of their own, sent as the owner's.
func (wb *web) continueSites(w http.ResponseWriter, r *http.Request) {
	md := wb.get(w, r)
	if md == nil {
		return
	}
	if !webProfiles[md.Phase] || wb.wr == nil {
		wb.fail(w, r, 404, "this session doesn't reach the web")
		return
	}
	st, err := wb.wr.state(r.Context(), md.ID)
	if err != nil {
		wb.fail(w, r, 502, err.Error())
		return
	}
	for _, p := range st.Pending {
		if p.Session == md.ID {
			wb.fail(w, r, 409, "a site request is still waiting: approve or decline it first")
			return
		}
	}
	results := wb.siteResults(md.ID)
	switch {
	case len(results) == 0:
		wb.fail(w, r, 409, "nothing was decided since your last message")
		return
	case wb.m.state(md.ID).Turn:
		wb.fail(w, r, 409, "the session is in the middle of a turn; Continue when it ends")
		return
	}
	wb.mu.Lock()
	if wb.resumed == nil {
		wb.resumed = map[string]time.Time{}
	}
	if t, ok := wb.resumed[md.ID]; ok && time.Since(t) < 15*time.Second { // a second tap
		wb.mu.Unlock()
		wb.done(w, r, "/s/"+md.ID)
		return
	}
	wb.resumed[md.ID] = time.Now()
	wb.mu.Unlock()
	text := "Your site requests were answered: " + strings.Join(results, "; ") +
		". Check `approved` for what you can read now, and carry on."
	user := r.Header.Get("Remote-User")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		if err := wb.m.prompt(ctx, md.ID, user, text, nil); err != nil {
			wb.m.note(md.ID, "error", err.Error())
		}
	}()
	wb.done(w, r, "/s/"+md.ID)
}

// ---------- writing to main as the owner's tap (M3 step 4) ----------

// maxDocBytes is the most a promoted excerpt or a brief may be: the
// broker's limit for an item file.
const maxDocBytes = 64 << 10

var promoteNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,59}$`)

// writeBrief makes the owner's research question the item's brief.md on
// main. It is the owner's own text, written knowing research searches with
// it; it is checked against the denylist all the same, and never replaces a
// brief that exists (a plan session changes that one).
func (wb *web) writeBrief(ctx context.Context, project, item, question, user string) error {
	switch {
	case len(question) > 4000:
		return errors.New("the question is too long: a paragraph or two (at most 4000 characters)")
	case !utf8.ValidString(question):
		return errors.New("the question must be text")
	case wb.deny.configured && !wb.deny.ok:
		return errors.New("the denylist couldn't be read, so no question can be checked; ask through a plan session")
	}
	if hits := wb.deny.hits(question); len(hits) > 0 {
		return fmt.Errorf("the question names something private (%s): research searches with it, so leave it out", strings.Join(hits, ", "))
	}
	path := "items/" + item + "/brief.md"
	ok, err := wb.g.hasFile(ctx, project, path)
	if err != nil {
		return err
	}
	if ok {
		return errors.New("this item has a brief.md already: leave the question empty to research it, or change it in a plan session")
	}
	now := time.Now().UTC()
	content := fmt.Sprintf("# Brief\n\n%s\n\n---\n\nWritten in sanctum by %s on %s as the question for research. Research searches with it: nothing private.\n",
		question, user, now.Format("2006-01-02"))
	_, err = wb.g.addToMain(ctx, project, path, []byte(content), "Research brief for "+item,
		fmt.Sprintf("Written in sanctum by %s (Authelia), %s, to start a research session.", user, now.Format(time.RFC3339)))
	if err != nil {
		return fmt.Errorf("writing brief.md: %w", err)
	}
	return nil
}

// promote makes an excerpt of a research report trusted input: the owner
// trims the text to what they vouch for and names it, and it goes to
// promoted/<name>.md on main, which plan and design read. The research file
// must be as the owner saw it (same commit), and an existing promoted file
// is never replaced.
func (wb *web) promote(w http.ResponseWriter, r *http.Request) {
	md := wb.get(w, r)
	if md == nil {
		return
	}
	f := r.PostForm
	src, seen, name := f.Get("source"), f.Get("commit"), strings.TrimSpace(f.Get("name"))
	text := strings.ReplaceAll(f.Get("text"), "\r\n", "\n")
	parts := strings.Split(src, "/")
	switch {
	case len(parts) != 2 || parts[0] != "research" || !docSegRe.MatchString(parts[1]) || !strings.HasSuffix(src, ".md"):
		wb.fail(w, r, 400, "only a research/ report can be promoted")
		return
	case !promoteNameRe.MatchString(name):
		wb.fail(w, r, 400, "name: lower-case letters, digits and hyphens, such as cilium-service-routing")
		return
	case strings.TrimSpace(text) == "":
		wb.fail(w, r, 400, "the excerpt is empty")
		return
	case len(text) > maxDocBytes-512 || !utf8.ValidString(text):
		wb.fail(w, r, 400, "the excerpt must be text, under 64 KiB")
		return
	}
	full := "items/" + md.Item + "/" + src
	now, err := wb.g.lastCommit(r.Context(), md.Project, full)
	switch {
	case err != nil:
		wb.fail(w, r, 502, err.Error())
		return
	case now == "" || now != seen:
		wb.fail(w, r, 409, "the report changed on main since you opened it; open it again")
		return
	}
	dest := "promoted/" + name + ".md"
	exists, err := wb.g.hasFile(r.Context(), md.Project, "items/"+md.Item+"/"+dest)
	if err != nil {
		wb.fail(w, r, 502, err.Error())
		return
	}
	if exists {
		wb.fail(w, r, 409, dest+" exists already: pick another name")
		return
	}
	user := r.Header.Get("Remote-User")
	at := time.Now().UTC()
	content := fmt.Sprintf("> Promoted by %s on %s from %s at %s: from here on, trusted input.\n\n%s\n",
		user, at.Format("2006-01-02"), src, now[:min(len(now), 12)], strings.TrimRight(text, "\n"))
	title := fmt.Sprintf("Promote %s as %s", src, dest)
	msg := fmt.Sprintf("Promoted in sanctum by %s (Authelia), %s, from items/%s/%s at %s.", user, at.Format(time.RFC3339), md.Item, src, now)
	if _, err := wb.g.addToMain(r.Context(), md.Project, "items/"+md.Item+"/"+dest, []byte(content), title, msg); err != nil {
		wb.fail(w, r, 502, "promote: "+err.Error())
		return
	}
	wb.m.note(md.ID, "promoted", fmt.Sprintf("%s promoted to %s by %s", src, dest, user))
	http.Redirect(w, r, "/s/"+md.ID+"/docs/"+dest, http.StatusSeeOther)
}

// phases says, for an item chosen in the start form, which phases can start
// on it and why the others can't (D58: each needs its inputs on main), so the
// form can say so before the owner submits. "new" is an item not made yet.
func (wb *web) phases(w http.ResponseWriter, r *http.Request) {
	p, item := r.URL.Query().Get("project"), r.URL.Query().Get("item")
	if !slices.Contains(wb.projects, p) || (item != "new" && !itemRe.MatchString(item)) {
		wb.fail(w, r, 404, "no such project or item")
		return
	}
	hasItem, hasBrief := false, false
	if item != "new" {
		var err error
		if hasItem, err = wb.g.hasFile(r.Context(), p, "items/"+item+"/item.md"); err == nil {
			hasBrief, err = wb.g.hasFile(r.Context(), p, "items/"+item+"/brief.md")
		}
		if err != nil {
			wb.fail(w, r, 502, err.Error())
			return
		}
	}
	out := map[string]map[string]any{
		"plan":   {"ok": true, "note": "writes item.md, brief.md and decisions.md"},
		"design": {"ok": hasItem, "note": "reads item.md, promoted/ and your code"},
	}
	if !hasItem {
		out["design"]["note"] = "needs this item's item.md on main: a plan session writes it"
	}
	if wb.wr != nil {
		switch {
		case hasBrief:
			out["research"] = map[string]any{"ok": true, "note": "researches this item's brief.md"}
		default:
			out["research"] = map[string]any{"ok": true, "question": true, "note": "no brief.md yet: type the question below and it becomes one"}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}
