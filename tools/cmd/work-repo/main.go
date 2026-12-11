// SPDX-License-Identifier: Apache-2.0

// work-repo is the front door's work-repo broker (DESIGN §9.6, D61, D68):
// the only way a session reads or writes its project's work repository. A
// session never names a repository, branch or item. Its token (worktoken,
// signed by the session service, passed by the supervisor as an MCP
// Authorization header) decides all of them:
//
//	repository  work/<project>, if the project is registered
//	directory   items/<item>/, the only place it reads or writes
//	branch      session/<session>, made from main at the first write
//	paths       the profile's table (policy.go)
//
// Every write is one commit with the session, profile and audit ID in its
// trailers. open_gate opens the PR to main; merging it is Jase's (D62), and
// Gitea's grants and branch protection, not this server, are what stop the
// bot from merging, pushing main, deleting branches or writing issues.
//
//	work-repo                     serve (configuration from the environment)
//	work-repo mint [flags]        print a token (laptop tests; the session service signs them later)
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/mcp"
	"github.com/runlevel-six/familiar/tools/internal/redact"
	"github.com/runlevel-six/familiar/tools/internal/worktoken"
)

var version = "dev"

var stdout io.Writer = os.Stdout // mint's output (tests swap it)

const mainBranch = "main"

type broker struct {
	// writes holds one lock per session branch: a write checks whether the
	// branch exists, reads the file's blob, then commits, and two writes at
	// once on a new branch would both try to make it (Goose sends the
	// handoff and a file together). One replica, so a lock here is enough.
	writes   sync.Map // repo + "\x00" + branch -> *sync.Mutex
	g        *gitea
	org      string   // the Gitea organization of work repositories (D68)
	projects []string // registered projects (from the registry, at deploy)
	siteRepo string   // owner/name of the site profile's repository
	key      []byte
	now      func() time.Time
}

// session is what one call acts on, all of it derived from the token.
type session struct {
	c      worktoken.Claims
	repo   string // work/<project>
	dir    string // items/<item>
	branch string // session/<session>
	prof   profile
}

func (b *broker) authenticate(r *http.Request) (mcp.Principal, error) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return mcp.Principal{}, errors.New("no bearer token")
	}
	c, err := worktoken.Verify(b.key, strings.TrimSpace(tok), b.now())
	if err != nil {
		return mcp.Principal{}, err
	}
	if !slices.Contains(b.projects, c.Project) {
		return mcp.Principal{}, fmt.Errorf("project %s is not registered", c.Project)
	}
	if b.org+"/"+c.Project == b.siteRepo { // never a session's own repository
		return mcp.Principal{}, fmt.Errorf("project %s is the site profile", c.Project)
	}
	return mcp.Principal{ID: c.Session + " " + c.Project + "/" + c.Item + " " + c.Profile, Value: c}, nil
}

func (b *broker) session(ctx context.Context) (*session, error) {
	c, ok := mcp.PrincipalFrom(ctx).Value.(worktoken.Claims)
	if !ok {
		return nil, errors.New("no session claims on the request")
	}
	prof, ok := profiles[c.Profile]
	if !ok {
		return nil, fmt.Errorf("no path table for profile %q", c.Profile)
	}
	return &session{c: c, repo: b.org + "/" + c.Project, dir: "items/" + c.Item,
		branch: "session/" + c.Session, prof: prof}, nil
}

// wrap turns Gitea errors into messages the model can act on.
func wrap(err error, what string) error {
	if err == nil {
		return nil
	}
	if te, ok := errors.AsType[*mcp.ToolError](err); ok {
		return te
	}
	if ae, ok := errors.AsType[*apiError](err); ok {
		switch ae.Status {
		case 404:
			return mcp.Errorf("%s: not found", what)
		case 409, 422:
			return mcp.Errorf("%s: Gitea refused it (%s); read the file again and retry", what, ae.Body)
		}
	}
	return err // internal: logged in full, the model sees a generic message
}

// readRef is the branch reads come from: the session's own, once it exists.
func (b *broker) readRef(ctx context.Context, s *session) (string, error) {
	ok, err := b.g.branchExists(ctx, s.repo, s.branch)
	if err != nil {
		return "", wrap(err, "session branch")
	}
	if ok {
		return s.branch, nil
	}
	return mainBranch, nil
}

func (b *broker) listFiles(ctx context.Context) (any, error) {
	s, err := b.session(ctx)
	if err != nil {
		return nil, err
	}
	ref, err := b.readRef(ctx, s)
	if err != nil {
		return nil, err
	}
	var files []string
	top, err := b.g.list(ctx, s.repo, s.dir, ref)
	if err != nil && !isNotFound(err) {
		return nil, wrap(err, s.dir)
	}
	for _, e := range top {
		switch {
		case e.Type == "file" && s.prof.canRead(e.Name) == nil:
			files = append(files, e.Name)
		case e.Type == "dir" && s.prof.lists(e.Name):
			sub, err := b.g.list(ctx, s.repo, s.dir+"/"+e.Name, ref)
			if err != nil {
				return nil, wrap(err, e.Name)
			}
			for _, f := range sub {
				if f.Type == "file" && s.prof.canRead(e.Name+"/"+f.Name) == nil {
					files = append(files, e.Name+"/"+f.Name)
				}
			}
		}
	}
	sort.Strings(files)
	return map[string]any{"item": s.c.Item, "branch": ref, "files": files, "exists": len(top) > 0}, nil
}

func (b *broker) readFile(ctx context.Context, p string) (any, error) {
	s, err := b.session(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.prof.canRead(p); err != nil {
		return nil, err
	}
	ref, err := b.readRef(ctx, s)
	if err != nil {
		return nil, err
	}
	f, err := b.g.file(ctx, s.repo, s.dir+"/"+p, ref)
	if isNotFound(err) && ref != mainBranch {
		ref = mainBranch
		f, err = b.g.file(ctx, s.repo, s.dir+"/"+p, ref)
	}
	if err != nil {
		return nil, wrap(err, p)
	}
	if len(f.Content) > maxFileBytes {
		return nil, mcp.Errorf("%s is %d bytes, over the %d-byte read limit", p, len(f.Content), maxFileBytes)
	}
	return map[string]any{"path": p, "branch": ref, "content": string(f.Content)}, nil
}

// write commits one file to the session branch, making the branch from main
// at the first write.
func (b *broker) write(ctx context.Context, s *session, p, message string, content []byte) (any, error) {
	if err := checkContent(p, content); err != nil {
		return nil, err
	}
	mu, _ := b.writes.LoadOrStore(s.repo+"\x00"+s.branch, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	defer mu.(*sync.Mutex).Unlock()
	msg := oneLine(message)
	if len(msg) < 5 {
		return nil, mcp.Errorf("message: say in a few words what this change is")
	}
	exists, err := b.g.branchExists(ctx, s.repo, s.branch)
	if err != nil {
		return nil, wrap(err, "session branch")
	}
	from, newBranch := s.branch, ""
	if !exists {
		from, newBranch = mainBranch, s.branch
	}
	full := s.dir + "/" + p
	sha := ""
	switch f, err := b.g.file(ctx, s.repo, full, from); {
	case err == nil:
		if bytes.Equal(f.Content, content) {
			return map[string]any{"path": p, "branch": s.branch, "unchanged": true}, nil
		}
		sha = f.SHA
	case !isNotFound(err):
		return nil, wrap(err, p)
	}
	commit, err := b.g.putFile(ctx, s.repo, from, newBranch, full, sha, msg+trailers(s.c, mcp.AuditID(ctx)), content)
	if err != nil {
		return nil, wrap(err, p)
	}
	return map[string]any{"path": p, "branch": s.branch, "commit": commit, "created": sha == ""}, nil
}

func (b *broker) writeFile(ctx context.Context, p, content, message string) (any, error) {
	s, err := b.session(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.prof.canWrite(p); err != nil {
		return nil, err
	}
	return b.write(ctx, s, p, message, []byte(content))
}

func (b *broker) writeHandoff(ctx context.Context, content string) (any, error) {
	s, err := b.session(ctx)
	if err != nil {
		return nil, err
	}
	if s.prof.handoff == "" {
		return nil, mcp.OutOfScopef("this session's profile doesn't write handoffs")
	}
	return b.write(ctx, s, s.prof.handoff+s.c.Session+".md", "Handoff from session "+s.c.Session, []byte(content))
}

// readSiteProfile reads site-profile.md on main of the site-profile repo,
// a repository of its own that Jase changes by merge (the broker's team may
// only read it).
func (b *broker) readSiteProfile(ctx context.Context) (any, error) {
	s, err := b.session(ctx)
	if err != nil {
		return nil, err
	}
	if !s.prof.siteProfile {
		return nil, mcp.OutOfScopef("this session's profile doesn't read the site profile")
	}
	f, err := b.g.file(ctx, b.siteRepo, "site-profile.md", mainBranch)
	if err != nil {
		return nil, wrap(err, "the site profile")
	}
	return map[string]any{"repository": b.siteRepo, "branch": mainBranch, "content": string(f.Content)}, nil
}

func (b *broker) openGate(ctx context.Context, title, summary string) (any, error) {
	s, err := b.session(ctx)
	if err != nil {
		return nil, err
	}
	t := oneLine(title)
	if len(t) < 5 {
		return nil, mcp.Errorf("title: say in a few words what this gate asks Jase to accept")
	}
	if len(strings.TrimSpace(summary)) < 20 {
		return nil, mcp.Errorf("summary: say what changed and what Jase is accepting by merging")
	}
	exists, err := b.g.branchExists(ctx, s.repo, s.branch)
	if err != nil {
		return nil, wrap(err, "session branch")
	}
	if !exists {
		return nil, mcp.Errorf("nothing to merge yet: this session hasn't written anything")
	}
	pr, err := b.g.openPullFor(ctx, s.repo, s.branch)
	if err != nil {
		return nil, wrap(err, "pull requests")
	}
	if pr != nil {
		return map[string]any{"number": pr.Number, "url": pr.HTMLURL, "already_open": true}, nil
	}
	body := fmt.Sprintf("**Gate** for `%s`, %s session `%s`. Merging is accepting it (D62).\n\n"+
		"Summary, as the session wrote it:\n\n```text\n%s\n```\n\nOpened by the work-repo broker, audit ID `%s`.",
		s.dir, s.c.Profile, s.c.Session, plain(summary, 4000), mcp.AuditID(ctx))
	pr, err = b.g.openPR(ctx, s.repo, s.branch, mainBranch, oneLine(s.c.Item+": "+t), body)
	if err != nil {
		return nil, wrap(err, "pull request")
	}
	return map[string]any{"number": pr.Number, "url": pr.HTMLURL, "already_open": false}, nil
}

func decode[T any](args json.RawMessage) (T, error) {
	var v T
	err := mcp.Decode(args, &v)
	return v, err
}

func (b *broker) tools() []mcp.Tool {
	return []mcp.Tool{
		{
			Name: "list_files", Title: "List your item's files",
			Description: "List the files of this session's work item that you may read, from your session branch once you have written something, else from main. Paths are relative to the item's directory.",
			InputSchema: mcp.Object(map[string]any{}),
			Handler:     func(ctx context.Context, _ json.RawMessage) (any, error) { return b.listFiles(ctx) },
		},
		{
			Name: "read_file", Title: "Read a file of your item",
			Description: "Read one file of this session's work item: item.md, brief.md, decisions.md, or a file in handoffs/ (notes from earlier sessions: read them first) or promoted/ (excerpts Jase promoted: trusted input). A research session reads brief.md (the question) and research/ only, earlier research handoffs included (research/handoff-<session>.md). Reads your session branch first, then main.",
			InputSchema: mcp.Object(map[string]any{"path": mcp.Str("Path relative to the item, such as item.md or handoffs/<session>.md")}, "path"),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				in, err := decode[struct {
					Path string `json:"path"`
				}](args)
				if err != nil {
					return nil, err
				}
				return b.readFile(ctx, in.Path)
			},
		},
		{
			Name: "write_file", Title: "Write a file of your item", Write: true,
			Description: "Replace (or create) one file of this session's work item with the content given, as one commit on your session branch. Never main: Jase accepts the work by merging the gate. A plan session writes item.md (status, phase, links), brief.md (the question, written to be shareable: research sees it and nothing else, so keep anything private out) and decisions.md (proposed decisions; they count once merged). A design session writes item.md, decisions.md, eval/checks.yaml (the acceptance checks, which Jase approves at the gate) and design/<name>.md: the design doc (public once published, so nothing private) and design/deploy-note.md (private: how it deploys here). A research session writes research/<name>.md only: reports that cite their sources (the URL of every page a claim comes from). Text, at most 64 KiB.",
			InputSchema: mcp.Object(map[string]any{
				"path":    mcp.Str("Path relative to the item: item.md, brief.md or decisions.md in a plan session; item.md, decisions.md, eval/checks.yaml or design/<name>.md in a design session; research/<name>.md in a research session"),
				"content": mcp.Str("The complete new content"),
				"message": mcp.Str("One line: what this change is (the commit message)"),
			}, "path", "content", "message"),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				in, err := decode[struct {
					Path    string `json:"path"`
					Content string `json:"content"`
					Message string `json:"message"`
				}](args)
				if err != nil {
					return nil, err
				}
				return b.writeFile(ctx, in.Path, in.Content, in.Message)
			},
		},
		{
			Name: "read_site_profile", Title: "Read the site profile",
			Description: "Read the site profile: facts about the cluster this project runs on (one node, storage classes, ingress and sign-in, how apps are deployed, resource limits), as Jase approved them. Design sessions only. Facts for designing; the public design doc may describe needs (\"a persistent volume\") but not this site's names or hosts.",
			InputSchema: mcp.Object(map[string]any{}),
			Handler:     func(ctx context.Context, _ json.RawMessage) (any, error) { return b.readSiteProfile(ctx) },
		},
		{
			Name: "write_handoff", Title: "Write this session's handoff", Write: true,
			Description: "Write this session's handoff note before the session ends: what was done, what comes next, open questions. The next session reads it first; transcripts aren't kept in the repository. Writing it again replaces it. Plan and design sessions write handoffs/<this session>.md; a research session writes research/handoff-<this session>.md, which only research sessions read (plan and design see research only as excerpts Jase promotes).",
			InputSchema: mcp.Object(map[string]any{"content": mcp.Str("Markdown: ## Done, ## Next, ## Open questions")}, "content"),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				in, err := decode[struct {
					Content string `json:"content"`
				}](args)
				if err != nil {
					return nil, err
				}
				return b.writeHandoff(ctx, in.Content)
			},
		},
		{
			Name: "open_gate", Title: "Ask Jase to accept this session's work", Write: true,
			Description: "Open the gate: a pull request from your session branch to main, for Jase to merge. Merging is how he accepts the work; you can't merge. If the gate is already open this returns it, and later writes still land in it. Write the handoff first.",
			InputSchema: mcp.Object(map[string]any{
				"title":   mcp.Str("One line: what Jase accepts by merging"),
				"summary": mcp.Str("What changed and why, plain text"),
			}, "title", "summary"),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				in, err := decode[struct {
					Title   string `json:"title"`
					Summary string `json:"summary"`
				}](args)
				if err != nil {
					return nil, err
				}
				return b.openGate(ctx, in.Title, in.Summary)
			},
		},
	}
}

func list(s string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' }) {
		if !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	sort.Strings(out)
	return out
}

func readKey(file string) ([]byte, error) {
	key, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	key = bytes.TrimSpace(key)
	if len(key) < worktoken.MinKeyBytes {
		return nil, fmt.Errorf("work-token key shorter than %d bytes", worktoken.MinKeyBytes)
	}
	return key, nil
}

// mint prints a token. Only for laptop tests until the session service
// signs them; it needs the key file, so it is no wider than the key.
func mint(args []string) error {
	fs := flag.NewFlagSet("mint", flag.ContinueOnError)
	keyFile := fs.String("key-file", os.Getenv("WORK_TOKEN_KEY_FILE"), "HMAC key file")
	c := worktoken.Claims{}
	fs.StringVar(&c.Session, "session", "", "session id")
	fs.StringVar(&c.Project, "project", "", "registered project")
	fs.StringVar(&c.Item, "item", "", "<YYYY-MM-DD>-<slug>")
	fs.StringVar(&c.Profile, "profile", worktoken.ProfilePlan, "profile")
	ttl := fs.Duration("ttl", time.Hour, "lifetime (at most 24h)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *ttl <= 0 || *ttl > worktoken.MaxLifetime {
		return fmt.Errorf("ttl must be more than 0 and at most %s", worktoken.MaxLifetime)
	}
	key, err := readKey(*keyFile)
	if err != nil {
		return err
	}
	c.Exp = time.Now().Add(*ttl).Unix()
	tok, err := worktoken.Sign(key, c)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, tok)
	return err
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "mint" {
		if err := mint(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "mint:", err)
			os.Exit(1)
		}
		return
	}
	log := mcp.NewLogger()
	fail := func(msg string, err error) {
		log.Error("fatal", "msg", msg, "err", fmt.Sprint(err))
		os.Exit(1)
	}
	tok, err := os.ReadFile(mcp.Env("GITEA_TOKEN_FILE", "/secrets/gitea/token"))
	if err != nil || len(bytes.TrimSpace(tok)) == 0 {
		fail("reading the Gitea token", err)
	}
	key, err := readKey(mcp.Env("WORK_TOKEN_KEY_FILE", "/secrets/work-token-key/key"))
	if err != nil {
		fail("reading the work-token key", err)
	}
	projects := list(os.Getenv("PROJECTS"))
	if len(projects) == 0 {
		fail("PROJECTS is empty", nil)
	}
	for _, p := range projects {
		if !segmentRe.MatchString(p) || strings.HasPrefix(p, "_") || path.Clean(p) != p {
			fail("PROJECTS: not a project name: "+p, nil)
		}
	}
	b := &broker{
		g: &gitea{base: strings.TrimRight(mcp.Env("GITEA_URL", "http://gitea.gitea.svc.cluster.local:3000"), "/"),
			token: string(bytes.TrimSpace(tok)), http: newHTTPClient()},
		org: mcp.Env("WORK_ORG", "work"), projects: projects, key: key, now: time.Now,
		siteRepo: mcp.Env("SITE_PROFILE_REPO", "work/site-profile"),
	}
	s := &mcp.Server{
		Name: "work-repo", Version: version, Log: log, RatePerMinute: 60,
		Instructions: "Reads and writes this session's work item in its project's work repository. Read the handoffs first; write on your session branch; open the gate for Jase to merge.",
		Tools:        b.tools(),
		Authenticate: b.authenticate,
		// Item files are whole Markdown documents.
		Redact:         redact.Options{MaxString: 80 << 10},
		MaxResultBytes: 256 << 10,
	}
	if err := mcp.Serve(s, mcp.Env("LISTEN", ":8080")); err != nil {
		fail("serve", err)
	}
}
