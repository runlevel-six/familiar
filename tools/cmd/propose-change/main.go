// SPDX-License-Identifier: Apache-2.0

// propose-change is the watch officer's only write path (design §7, D35): it
// turns a proposed edit of app manifests into a pull request on the app
// repository in Gitea, as the gideon-bot user. The agent never holds the
// token. Gitea's branch protection keeps the bot from pushing to or merging
// into main, and Jase reviews every PR; this server adds a second layer
// (policy.go), writes an audit line per call, and puts the call's audit ID
// in the PR so the review can trace it.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/mcp"
	"github.com/runlevel-six/familiar/tools/internal/redact"
)

var version = "dev"

const baseBranch = "main"

type broker struct {
	g     *gitea
	pol   *policy
	bot   string // the bot's Gitea login
	owner string // whose reviews and comments are shown back (Jase)
	now   func() time.Time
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
	return err // internal error: logged in full, the model sees a generic message
}

func (b *broker) listManifests(ctx context.Context, dir string) (any, error) {
	if dir != "" {
		if _, err := b.pol.checkReadPath(dir + "/x.yaml"); err != nil {
			return nil, err
		}
	}
	tree, err := b.g.tree(ctx, baseBranch)
	if err != nil {
		return nil, wrap(err, "repository tree")
	}
	byDir := map[string][]string{}
	for _, e := range tree {
		if e.Type != "blob" {
			continue
		}
		top, _, ok := strings.Cut(e.Path, "/")
		if !ok || !slices.Contains(b.pol.appDirs, top) || (dir != "" && top != dir) {
			continue
		}
		byDir[top] = append(byDir[top], e.Path)
	}
	for _, v := range byDir {
		sort.Strings(v)
	}
	return map[string]any{"repository": b.g.owner + "/" + b.g.repo, "branch": baseBranch, "files": byDir}, nil
}

func (b *broker) readManifest(ctx context.Context, p string) (any, error) {
	if _, err := b.pol.checkReadPath(p); err != nil {
		return nil, err
	}
	f, err := b.g.file(ctx, p, baseBranch)
	if err != nil {
		return nil, wrap(err, p)
	}
	if len(f.Content) > maxFileBytes {
		// Never hand back a truncated copy that could be proposed back whole.
		return nil, mcp.Errorf("%s is %d bytes, over the %d-byte read limit; it is data, not something to edit through a proposal", p, len(f.Content), maxFileBytes)
	}
	return map[string]any{"path": p, "branch": baseBranch, "content": string(f.Content)}, nil
}

type proposedFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

type proposal struct {
	Title     string         `json:"title"`
	Diagnosis string         `json:"diagnosis"`
	Evidence  []string       `json:"evidence"`
	Files     []proposedFile `json:"files"`
}

func (b *broker) propose(ctx context.Context, in proposal) (any, error) {
	t := title(in.Title)
	if len(t) < 5 {
		return nil, mcp.Errorf("title: say what the change does in a few words")
	}
	if len(strings.TrimSpace(in.Diagnosis)) < 20 {
		return nil, mcp.Errorf("diagnosis: explain what is wrong, how you know, and why this change fixes it")
	}
	if err := checkEvidence(in.Evidence); err != nil {
		return nil, err
	}
	if len(in.Files) == 0 || len(in.Files) > maxFiles {
		return nil, mcp.Errorf("files: between 1 and %d files", maxFiles)
	}
	seen := map[string]bool{}
	for _, f := range in.Files {
		if seen[f.Path] {
			return nil, mcp.Errorf("files: %s is listed twice", f.Path)
		}
		seen[f.Path] = true
		if _, err := b.pol.checkPath(f.Path); err != nil {
			return nil, err
		}
	}

	open, err := b.g.pulls(ctx, "open", 50)
	if err != nil {
		return nil, wrap(err, "open pull requests")
	}
	mine := 0
	for _, pr := range open {
		if pr.User.Login == b.bot {
			mine++
		}
	}
	if mine >= b.pol.maxOpenPRs {
		return nil, mcp.Errorf("you already have %d open proposals (the limit); wait for Jase to review them (list_proposals)", mine)
	}

	changes := make([]fileChange, 0, len(in.Files))
	for _, f := range in.Files {
		cur, err := b.g.file(ctx, f.Path, baseBranch)
		if err != nil {
			return nil, wrap(err, f.Path+" (only existing files can be changed)")
		}
		content := []byte(f.Content)
		if string(cur.Content) == f.Content {
			return nil, mcp.Errorf("%s: the content is the same as on main", f.Path)
		}
		if err := b.pol.checkContent(f.Path, cur.Content, content); err != nil {
			return nil, err
		}
		changes = append(changes, fileChange{Path: f.Path, SHA: cur.SHA, Content: content})
	}

	id := mcp.AuditID(ctx)
	branch := fmt.Sprintf("gideon/%s-%s-%s", b.now().UTC().Format("20060102"), slug(t), id[:min(len(id), 6)])
	msg := fmt.Sprintf("%s\n\nProposed by GIDEON through propose-change.\n\nAudit-ID: %s\n", t, id)
	sha, err := b.g.commitToNewBranch(ctx, baseBranch, branch, msg, changes)
	if err != nil {
		return nil, wrap(err, "commit")
	}
	pr, err := b.g.openPR(ctx, branch, baseBranch, t, prBody(id, in, changes, b.namespaces(ctx, changes)))
	if err != nil {
		return nil, wrap(err, "pull request (the branch "+branch+" was pushed)")
	}
	out := map[string]any{"pull_request": pr.Number, "url": pr.HTMLURL, "branch": branch, "commit": sha,
		"note": "Jase reviews and merges; nothing changes in the cluster until he applies it.", "review_requested": false}
	// A failed review request doesn't undo the proposal; say so instead.
	if err := b.g.requestReview(ctx, pr.Number, []string{b.owner}); err == nil {
		out["review_requested"] = true
	}
	return out, nil
}

var kustomizeNSRe = regexp.MustCompile(`(?m)^namespace:\s*["']?([a-z0-9][a-z0-9-]*)["']?\s*$`)

// namespaces maps each changed file's directory to the namespace its
// kustomization sets. Exported manifests carry no namespace of their own, so
// applying one without -n would create it in default.
func (b *broker) namespaces(ctx context.Context, changes []fileChange) map[string]string {
	out := map[string]string{}
	for _, c := range changes {
		dir := path.Dir(c.Path)
		if _, done := out[dir]; done {
			continue
		}
		out[dir] = ""
		for _, name := range []string{"kustomization.yaml", "kustomization.yml"} {
			if f, err := b.g.file(ctx, dir+"/"+name, baseBranch); err == nil {
				if m := kustomizeNSRe.FindSubmatch(f.Content); m != nil {
					out[dir] = string(m[1])
				}
				break
			}
		}
	}
	return out
}

func prBody(id string, in proposal, changes []fileChange, nsByDir map[string]string) string {
	var sb strings.Builder
	sb.WriteString("Proposed by **GIDEON**, the watch officer, through `propose-change`. ")
	sb.WriteString("Review it like any untrusted contribution: GIDEON reads cluster output that the apps themselves can influence. ")
	sb.WriteString("The text below is the model's own, shown as plain text.\n\n")
	fmt.Fprintf(&sb, "**Audit ID of this proposal:** `%s`\n\n", id)
	sb.WriteString("### Diagnosis\n\n```text\n")
	sb.WriteString(plain(in.Diagnosis, 6000))
	sb.WriteString("\n```\n\n### Evidence (tool audit IDs)\n\n")
	for _, e := range in.Evidence {
		fmt.Fprintf(&sb, "- `%s`\n", e)
	}
	sb.WriteString("\n### Files\n\n")
	for _, c := range changes {
		fmt.Fprintf(&sb, "- `%s`\n", c.Path)
	}
	sb.WriteString("\n### Applying\n\nMerging changes nothing in the cluster. After merging, apply the merged files from `main`")
	sb.WriteString(" (exported manifests carry no namespace, so `-n` is required), then re-export and run `push-gitea.sh --merged-applied`:\n\n```sh\n")
	byNS := map[string][]string{}
	var order []string
	for _, c := range changes {
		ns := nsByDir[path.Dir(c.Path)]
		if _, ok := byNS[ns]; !ok {
			order = append(order, ns)
		}
		byNS[ns] = append(byNS[ns], c.Path)
	}
	var redacted []string
	for _, c := range changes {
		if bytes.Contains(c.Content, []byte("REDACTED")) {
			redacted = append(redacted, c.Path)
		}
	}
	if len(redacted) > 0 {
		// The export replaces plaintext credentials with REDACTED; applying
		// the file would write the placeholder over the live value (found
		// 2026-12-03). The diff below shows it; apply only the change.
		sb.WriteString("**Don't apply these files as they are:** ")
		for i, f := range redacted {
			if i > 0 {
				sb.WriteString(", ")
			}
			fmt.Fprintf(&sb, "`%s`", f)
		}
		sb.WriteString(" contain the export's `REDACTED` placeholders, and applying them would overwrite the live values. ")
		sb.WriteString("Run the diff to confirm, then apply only this PR's change (for example `kubectl patch` of the changed fields).\n\n```sh\n")
		for _, ns := range order {
			target := "-n " + ns
			if ns == "" {
				target = "-n <namespace: not found in the kustomization, check before applying>"
			}
			fmt.Fprintf(&sb, "kubectl diff --server-side %s", target)
			for _, f := range byNS[ns] {
				fmt.Fprintf(&sb, " -f %s", f)
			}
			sb.WriteString("\n")
		}
		sb.WriteString("```\n")
		return sb.String()
	}
	for _, ns := range order {
		target := "-n " + ns
		if ns == "" {
			target = "-n <namespace: not found in the kustomization, check before applying>"
		}
		fmt.Fprintf(&sb, "kubectl diff --server-side %s", target)
		for _, f := range byNS[ns] {
			fmt.Fprintf(&sb, " -f %s", f)
		}
		fmt.Fprintf(&sb, "\nkubectl apply --server-side %s", target)
		for _, f := range byNS[ns] {
			fmt.Fprintf(&sb, " -f %s", f)
		}
		sb.WriteString("\n")
	}
	sb.WriteString("```\n")
	return sb.String()
}

type proposalSummary struct {
	Number   int             `json:"number"`
	Title    string          `json:"title"`
	State    string          `json:"state"` // open, merged, closed
	URL      string          `json:"url"`
	Created  string          `json:"created"`
	Updated  string          `json:"updated"`
	Feedback []ownerFeedback `json:"feedback,omitempty"`
}

type ownerFeedback struct {
	Kind string `json:"kind"` // review state or "comment"
	At   string `json:"at"`
	Text string `json:"text,omitempty"`
}

func (b *broker) listProposals(ctx context.Context, state string, limit int) (any, error) {
	prs, err := b.g.pulls(ctx, state, 50)
	if err != nil {
		return nil, wrap(err, "pull requests")
	}
	out := []proposalSummary{}
	for _, pr := range prs {
		// The author is enough: only this broker opens PRs as the bot. Not the
		// branch: once a merged PR's branch is deleted, Gitea reports its
		// head as refs/pull/N/head, and those PRs vanished from the list.
		if pr.User.Login != b.bot {
			continue
		}
		s := proposalSummary{Number: pr.Number, Title: pr.Title, State: pr.State, URL: pr.HTMLURL, Created: pr.Created, Updated: pr.Updated}
		if pr.Merged {
			s.State = "merged"
		}
		// Only the owner's words come back: anything else on a PR is as
		// untrusted as the rest of the cluster.
		if revs, err := b.g.reviews(ctx, pr.Number); err == nil {
			for _, r := range revs {
				if r.User.Login == b.owner && r.State != "PENDING" {
					s.Feedback = append(s.Feedback, ownerFeedback{Kind: strings.ToLower(r.State), At: r.Submitted, Text: plain(r.Body, 1500)})
				}
			}
		}
		if cs, err := b.g.comments(ctx, pr.Number); err == nil {
			for _, c := range cs {
				if c.User.Login == b.owner {
					s.Feedback = append(s.Feedback, ownerFeedback{Kind: "comment", At: c.Created, Text: plain(c.Body, 1500)})
				}
			}
		}
		sort.Slice(s.Feedback, func(i, j int) bool { return s.Feedback[i].At < s.Feedback[j].At })
		out = append(out, s)
		if len(out) >= limit {
			break
		}
	}
	return map[string]any{"proposals": out}, nil
}

func (b *broker) tools() []mcp.Tool {
	dirs := strings.Join(b.pol.appDirs, ", ")
	return []mcp.Tool{
		{
			Name: "list_app_manifests", Title: "List app manifests",
			Description: "List the manifest files on main in the app repository (" + b.g.owner + "/" + b.g.repo + "), by app directory. These are exported from the live cluster, so they can lag behind it. App directories: " + dirs + ".",
			InputSchema: mcp.Object(map[string]any{"app": mcp.Str("One app directory; omit for all")}),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				var in struct {
					App string `json:"app"`
				}
				if err := mcp.Decode(args, &in); err != nil {
					return nil, err
				}
				return b.listManifests(ctx, in.App)
			},
		},
		{
			Name: "read_app_manifest", Title: "Read an app manifest or its notes",
			Description: "Read one file from main in the app repository: a manifest (.yaml, .yml), or an app's notes (.md: NOTES.md is Jase's hand-written context, README.md is generated by the export). Read the manifest before proposing a change to it (propose_change replaces the whole file), and the app's NOTES.md if there is one, for why things are set as they are. Notes can't be changed through you.",
			InputSchema: mcp.Object(map[string]any{"path": mcp.Str("Path such as <app>/deployment-<name>.yaml, from list_app_manifests")}, "path"),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				var in struct {
					Path string `json:"path"`
				}
				if err := mcp.Decode(args, &in); err != nil {
					return nil, err
				}
				return b.readManifest(ctx, in.Path)
			},
		},
		{
			Name: "propose_change", Title: "Propose a change as a pull request", Write: true,
			Description: "Open a pull request on the app repository for Jase to review. Each file you list replaces that existing file's whole content on a new gideon/* branch. " +
				"Only existing .yaml files in the app directories can be changed (not kustomization files), and not RBAC, network policies, Secrets, or anything that gives a pod the node. " +
				"Jase is asked to review it automatically. Nothing reaches the cluster until he merges and applies it. Give the diagnosis (what is wrong, how you know, why this fixes it) and, as evidence, the audit IDs of the tool calls that showed it. " +
				"Only propose a change Jase asked for or agreed to in conversation.",
			InputSchema: mcp.Object(map[string]any{
				"title":     mcp.Str("One line: what the change does"),
				"diagnosis": mcp.Str("What is wrong, the evidence, and why this change fixes it; plain text"),
				"evidence":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "minItems": 1, "maxItems": 20, "description": "Audit IDs (familiar/audit-id) of the tool calls that support the diagnosis"},
				"files": map[string]any{"type": "array", "minItems": 1, "maxItems": maxFiles, "description": "Files to replace",
					"items": mcp.Object(map[string]any{"path": mcp.Str("Existing manifest path"), "content": mcp.Str("The complete new file content")}, "path", "content")},
			}, "title", "diagnosis", "evidence", "files"),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				var in proposal
				if err := mcp.Decode(args, &in); err != nil {
					return nil, err
				}
				return b.propose(ctx, in)
			},
		},
		{
			Name: "list_proposals", Title: "List your proposals",
			Description: "Your pull requests on the app repository, newest first, with their state (open, merged, closed) and Jase's reviews and comments on them.",
			InputSchema: mcp.Object(map[string]any{
				"state": mcp.Enum("Which to list (default open)", "open", "closed", "all"),
				"limit": mcp.Int("At most this many (default 10)", 1, 50),
			}),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				var in struct {
					State string `json:"state"`
					Limit int    `json:"limit"`
				}
				if err := mcp.Decode(args, &in); err != nil {
					return nil, err
				}
				if in.State == "" {
					in.State = "open"
				}
				if in.Limit == 0 {
					in.Limit = 10
				}
				return b.listProposals(ctx, in.State, in.Limit)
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

func main() {
	log := mcp.NewLogger()
	fail := func(msg string, err error) {
		log.Error("fatal", "msg", msg, "err", fmt.Sprint(err))
		os.Exit(1)
	}
	tok, err := os.ReadFile(mcp.Env("GITEA_TOKEN_FILE", "/secrets/token"))
	if err != nil || len(strings.TrimSpace(string(tok))) == 0 {
		fail("reading the Gitea token", err)
	}
	owner, repo, ok := strings.Cut(os.Getenv("GITEA_REPO"), "/")
	if !ok || owner == "" || repo == "" {
		fail("GITEA_REPO must be owner/repo", nil)
	}
	appDirs := list(os.Getenv("APP_DIRS"))
	if len(appDirs) == 0 {
		fail("APP_DIRS is empty", nil)
	}
	for _, d := range appDirs {
		if strings.HasPrefix(d, "familiar") || !segmentRe.MatchString(d) {
			fail("APP_DIRS: not an app directory: "+d, nil)
		}
	}
	maxOpen, err := strconv.Atoi(mcp.Env("MAX_OPEN_PROPOSALS", "5"))
	if err != nil || maxOpen < 1 {
		fail("MAX_OPEN_PROPOSALS", err)
	}
	b := &broker{
		g: &gitea{base: strings.TrimRight(mcp.Env("GITEA_URL", "http://gitea.gitea.svc.cluster.local:3000"), "/"),
			owner: owner, repo: repo, token: strings.TrimSpace(string(tok)), http: newHTTPClient()},
		pol:   &policy{appDirs: appDirs, denyNS: list(os.Getenv("DENY_NAMESPACES")), maxOpenPRs: maxOpen},
		bot:   mcp.Env("BOT_USER", "gideon-bot"),
		owner: mcp.Env("OWNER_USER", owner),
		now:   time.Now,
	}
	s := &mcp.Server{
		Name: "propose-change", Version: version, Log: log, RatePerMinute: 12,
		Instructions: "Proposes changes to app manifests as pull requests for Jase to review. Read before you propose; nothing reaches the cluster until Jase merges and applies it.",
		Tools:        b.tools(),
		// Manifests are long: allow whole files through (the server's default cap is 2000 characters).
		Redact:         redact.Options{MaxString: 160 << 10},
		MaxResultBytes: 512 << 10,
	}
	if err := mcp.Serve(s, mcp.Env("LISTEN", ":8080")); err != nil {
		fail("serve", err)
	}
}
