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
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/promtext"
)

//go:embed static
var static embed.FS

// web is the owner's side of the drafts service (D49). Only the ingress
// controller can reach it (network policy), and the ingress puts Authelia in
// front, which sets Remote-User. Every request must carry the owner's user.
type web struct {
	st        *store
	pub       *publisher
	owner     string // Authelia user allowed in
	origin    string // scheme://host of the public URL, for the Origin check
	csrfKey   []byte
	repoRead  string // repo-read base URL, for /private-reads
	deny      denylist
	http      *http.Client
	log       *slog.Logger
	metrics   *promtext.Registry
	now       func() time.Time
	pageTmpl  *template.Template
	indexTmpl *template.Template
}

// iconPathRe matches the paths Authelia's first rule bypasses on every host.
var iconPathRe = regexp.MustCompile(`^/(.*/)?(favicon[^/]*\.(ico|png|svg)|apple-touch-icon[^/]*\.png|icon-[0-9]+(x[0-9]+)?\.png|[^/]*\.webmanifest|manifest\.json|opensearch\.xml|browserconfig\.xml)$`)

const csp = "default-src 'none'; style-src 'self'; script-src 'self'; img-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

func (wb *web) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", wb.index)
	mux.HandleFunc("GET /d/{owner}/{repo}/{slug}", wb.page)
	mux.HandleFunc("GET /raw/{owner}/{repo}/{slug}/{file}", wb.raw)
	mux.HandleFunc("POST /d/{owner}/{repo}/{slug}/pr", wb.openPR)
	mux.Handle("GET /static/", http.FileServerFS(static))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		h.Set("X-Frame-Options", "DENY")
		// Scryglass's health probe (network policy: GET /healthz only, from
		// its pod). Answered before the owner check, reveals nothing.
		if r.URL.Path == "/healthz" && r.Method == http.MethodGet {
			_, _ = w.Write([]byte("ok\n"))
			return
		}
		// Authelia bypasses icon and manifest paths on every host, so
		// browsers fetch them with no Remote-User. There are none here:
		// answer 404 without counting it as a denied request.
		if iconPathRe.MatchString(r.URL.Path) {
			http.NotFound(w, r)
			return
		}
		if user := r.Header.Get("Remote-User"); wb.owner == "" || user != wb.owner {
			wb.metrics.Inc("drafts_web_denied_total")
			wb.log.Warn("web", "decision", "denied", "user", user, "path", r.URL.Path)
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (wb *web) draftFrom(r *http.Request) (*Draft, error) {
	return wb.st.Get(r.PathValue("owner")+"/"+r.PathValue("repo"), r.PathValue("slug"))
}

func pageURL(d *Draft) string { return "/d/" + d.Repo + "/" + d.Slug }

func (wb *web) csrf(user string, d *Draft, v int) string {
	m := hmac.New(sha256.New, wb.csrfKey)
	fmt.Fprintf(m, "pr\x00%s\x00%s\x00%d", user, key(d.Repo, d.Slug), v)
	return hex.EncodeToString(m.Sum(nil))
}

func (wb *web) index(w http.ResponseWriter, r *http.Request) {
	list, err := wb.st.List()
	if err != nil {
		http.Error(w, "reading drafts failed", http.StatusInternalServerError)
		return
	}
	type row struct {
		URL, Repo, Name, PR string
		Versions            int
		Saved               string
	}
	var rows []row
	for _, d := range list {
		rows = append(rows, row{pageURL(d), d.Repo, d.Slug, d.PR, len(d.Versions), d.Latest().SavedAt.Format("2006-01-02 15:04 UTC")})
	}
	_ = wb.indexTmpl.Execute(w, map[string]any{"Rows": rows})
}

type readInfo struct {
	OK            bool
	CompleteSince string
	Reads         []string
}

// privateReads asks repo-read which private repositories JETHRO read in the
// last day, for the warning on the page.
func (wb *web) privateReads(ctx context.Context) readInfo {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(wb.repoRead, "/")+"/private-reads", nil)
	if err != nil {
		return readInfo{}
	}
	resp, err := wb.http.Do(req)
	if err != nil {
		return readInfo{}
	}
	defer resp.Body.Close()
	var out struct {
		CompleteSince time.Time `json:"complete_since"`
		Reads         []struct {
			Repository string    `json:"repository"`
			LastRead   time.Time `json:"last_read"`
		} `json:"reads"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&out) != nil {
		return readInfo{}
	}
	ri := readInfo{OK: true, CompleteSince: out.CompleteSince.Format("2006-01-02 15:04 UTC")}
	cut := wb.now().Add(-24 * time.Hour)
	for _, rd := range out.Reads {
		if rd.LastRead.After(cut) {
			ri.Reads = append(ri.Reads, fmt.Sprintf("%s (last read %s)", rd.Repository, rd.LastRead.UTC().Format("15:04 UTC")))
		}
	}
	return ri
}

func (wb *web) page(w http.ResponseWriter, r *http.Request) {
	d, err := wb.draftFrom(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	n, _ := strconv.Atoi(r.URL.Query().Get("v"))
	v, content, err := wb.st.Content(d, n)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	view := r.URL.Query().Get("view")
	if view != "source" && view != "diff" {
		view = "rendered"
	}
	data := map[string]any{
		"D": d, "V": v, "View": view, "Page": pageURL(d), "Source": string(content),
		"Raw":    fmt.Sprintf("/raw/%s/%s/v%d.md", d.Repo, d.Slug, v.N),
		"Latest": v.N == d.Latest().N, "Reads": wb.privateReads(r.Context()),
		"Deny": map[string]any{"Configured": wb.deny.configured, "OK": wb.deny.ok, "Hits": wb.deny.hits(string(content))},
		"CSRF": wb.csrf(r.Header.Get("Remote-User"), d, v.N),
	}
	_, data["CanPR"] = wb.pub.routeFor(d.Repo)
	{
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		data["St"] = wb.pub.status(ctx, d, content)
		cancel()
	}
	switch view {
	case "rendered":
		data["HTML"] = template.HTML(render(string(content))) //nolint:gosec // render escapes all agent text
	case "diff":
		from, _ := strconv.Atoi(r.URL.Query().Get("from"))
		if from == 0 {
			for _, o := range d.Versions {
				if o.N < v.N {
					from = o.N
				}
			}
		}
		if from == 0 {
			data["NoDiff"] = "This is the first version."
			break
		}
		_, old, err := wb.st.Content(d, from)
		if err != nil {
			data["NoDiff"] = "That version no longer exists."
			break
		}
		lines, ok := diff(string(old), string(content))
		if !ok {
			data["NoDiff"] = "The versions are too large to compare."
			break
		}
		data["From"], data["Diff"] = from, lines
	}
	_ = wb.pageTmpl.Execute(w, data)
}

func (wb *web) raw(w http.ResponseWriter, r *http.Request) {
	d, err := wb.draftFrom(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	f := r.PathValue("file")
	n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(f, "v"), ".md"))
	if err != nil || f != fmt.Sprintf("v%d.md", n) {
		http.NotFound(w, r)
		return
	}
	_, content, err := wb.st.Content(d, n)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+d.Slug+`.md"`)
	_, _ = w.Write(content)
}

func (wb *web) openPR(w http.ResponseWriter, r *http.Request) {
	user := r.Header.Get("Remote-User")
	fail := func(status int, msg string) {
		wb.metrics.Inc("drafts_prs_total", "outcome", "refused")
		wb.log.Warn("open_pr", "decision", "refused", "user", user, "path", r.URL.Path, "reason", msg)
		http.Error(w, msg, status)
	}
	// Cross-site requests: the browser's Origin must be this site.
	if o := r.Header.Get("Origin"); o == "" || o != wb.origin {
		fail(http.StatusForbidden, "cross-origin request refused")
		return
	}
	d, err := wb.draftFrom(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		fail(http.StatusBadRequest, "bad form")
		return
	}
	n, _ := strconv.Atoi(r.PostForm.Get("v"))
	if n == 0 || !hmac.Equal([]byte(r.PostForm.Get("csrf")), []byte(wb.csrf(user, d, n))) {
		fail(http.StatusForbidden, "this page is out of date: reload it and try again")
		return
	}
	if n != d.Latest().N {
		fail(http.StatusConflict, "a newer version was saved since this page loaded: review it first")
		return
	}
	reads := wb.privateReads(r.Context())
	if (!reads.OK || len(reads.Reads) > 0) && r.PostForm.Get("confirm_private") != "yes" {
		fail(http.StatusPreconditionFailed, "private repositories were read through repo-read recently (or that couldn't be checked): confirm on the page that this document contains nothing from them")
		return
	}
	v, content, err := wb.st.Content(d, n)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	// The public-doc gate: nothing on the site's denylist leaves.
	if wb.deny.configured {
		if !wb.deny.ok {
			wb.log.Warn("open_pr", "decision", "refused", "reason", "denylist unreadable", "draft", key(d.Repo, d.Slug))
			fail(http.StatusPreconditionFailed, "the denylist couldn't be read, so this can't be checked: nothing is published until it can")
			return
		}
		if hits := wb.deny.hits(string(content)); len(hits) > 0 {
			wb.metrics.Inc("drafts_prs_total", "outcome", "denylisted")
			wb.log.Warn("open_pr", "decision", "refused", "reason", "denylisted terms", "draft", key(d.Repo, d.Slug), "version", n, "hits", len(hits))
			fail(http.StatusPreconditionFailed, fmt.Sprintf("this version contains %d denylisted term(s), listed on the page: change the draft before publishing", len(hits)))
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	res, err := wb.pub.publish(ctx, d, v, content, user)
	if err != nil {
		wb.metrics.Inc("drafts_prs_total", "outcome", "failed")
		wb.log.Warn("open_pr", "decision", "failed", "user", user, "draft", key(d.Repo, d.Slug), "version", n, "err", err.Error())
		http.Error(w, "Open PR failed: "+err.Error(), http.StatusBadGateway)
		return
	}
	_ = wb.st.SetPR(d, res.URL)
	wb.metrics.Inc("drafts_prs_total", "outcome", "opened")
	wb.log.Info("open_pr", "decision", "opened", "user", user, "draft", key(d.Repo, d.Slug), "version", n,
		"pr", res.URL, "existed", res.Existed, "commit", res.Commit, "private_reads_confirmed", len(reads.Reads))
	// Only ever redirect to GitHub.
	if u, err := url.Parse(res.URL); err == nil && u.Scheme == "https" && u.Host == "github.com" {
		http.Redirect(w, r, u.String(), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, pageURL(d), http.StatusSeeOther)
}

func mustTemplates() (*template.Template, *template.Template, error) {
	b, err := static.ReadFile("static/page.html")
	if err != nil {
		return nil, nil, err
	}
	i, err := static.ReadFile("static/index.html")
	if err != nil {
		return nil, nil, err
	}
	funcs := template.FuncMap{"op": func(b byte) string { return string(b) }}
	pt, err := template.New("page").Funcs(funcs).Parse(string(b))
	if err != nil {
		return nil, nil, err
	}
	it, err := template.New("index").Parse(string(i))
	if err != nil {
		return nil, nil, err
	}
	return pt, it, nil
}

var errNoOwner = errors.New("OWNER_USER is required")

func originOf(public string) (string, error) {
	u, err := url.Parse(public)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return "", errors.New("PUBLIC_URL must be an https URL")
	}
	return u.Scheme + "://" + u.Host, nil
}
