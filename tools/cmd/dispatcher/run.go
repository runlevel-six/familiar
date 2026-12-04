// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/buildtoken"
)

const (
	labelApproved = "build-approved"
	labelRunning  = "build-running"
	labelPROpen   = "build-pr-open"
	labelFailed   = "build-failed"
	labelVerifyOK = "verify-passed"
	labelVerifyNo = "verify-failed"
	labelCIPassed = "ci-passed"
	labelCIFailed = "ci-failed"
)

var steps = []string{buildtoken.StepPrefetch, buildtoken.StepBuild, buildtoken.StepVerify}

type dispatcher struct {
	cfg  *config
	gh   *github
	kube *kubeAPI
	key  []byte
	now  func() time.Time
	log  *slog.Logger
}

// tick does one round: report CI on the builder's open PRs, then advance the
// build in progress, or start the oldest approved one. One build at a time
// (DESIGN §9.1a).
func (d *dispatcher) tick(ctx context.Context) error {
	d.reportCI(ctx)
	return d.step(ctx)
}

// ciNoAccessLogged limits the "needs Checks: read" warning to one an hour.
var ciNoAccessLogged time.Time

// reportCI labels each open builder PR ci-passed or ci-failed once GitHub CI
// has finished on its head commit, and on a failure comments which checks
// failed. CI on builder PRs runs only after the owner's ci-approved label, so
// a PR with no runs, or only skipped ones, is left alone. Public repositories'
// check runs are readable with the PR App as it is; for a private one it
// would need "Checks: read", and without it this logs once an hour and does
// nothing else. Problems never stop the build loop.
func (d *dispatcher) reportCI(ctx context.Context) {
	for _, rc := range d.cfg.Repos {
		prs, err := d.gh.builderPRs(ctx, rc.Upstream, rc.ForkOwner)
		if err != nil {
			d.log.Warn("listing builder PRs", "repo", rc.Upstream, "err", err.Error())
			continue
		}
		for _, p := range prs {
			runs, err := d.gh.checkRuns(ctx, rc.Upstream, p.Head.SHA)
			if ae, ok := errors.AsType[*apiError](err); ok && (ae.Status == 403 || ae.Status == 404) {
				if d.now().Sub(ciNoAccessLogged) > time.Hour {
					d.log.Info("CI reporting is off for this repository: the PR App can't read its check runs (a private repository needs Checks: read)", "repo", rc.Upstream)
					ciNoAccessLogged = d.now()
				}
				return
			}
			if err != nil {
				d.log.Warn("reading check runs", "repo", rc.Upstream, "pr", p.Number, "err", err.Error())
				continue
			}
			verdict, failed := ciVerdict(runs)
			if verdict == "" || p.hasLabel(verdict) {
				continue
			}
			other := map[string]string{labelCIPassed: labelCIFailed, labelCIFailed: labelCIPassed}[verdict]
			d.gh.removeLabel(ctx, rc.Upstream, p.Number, other)
			if err := d.gh.addLabels(ctx, rc.Upstream, p.Number, verdict); err != nil {
				d.log.Warn("labelling CI result", "pr", p.Number, "err", err.Error())
				continue
			}
			d.log.Info("ci result", "repo", rc.Upstream, "pr", p.Number, "result", verdict, "sha", p.Head.SHA)
			if verdict == labelCIFailed {
				var sb strings.Builder
				fmt.Fprintf(&sb, "**familiar builder:** GitHub CI failed on %s:\n\n", p.Head.SHA[:12])
				for _, r := range failed {
					fmt.Fprintf(&sb, "- [%s](%s): %s\n", r.Name, r.HTMLURL, r.Conclusion)
				}
				sb.WriteString("\nThe PR's verify label shows what the build's own checks found. If they disagree, CI usually checks something verify can't do offline, such as building images or downloading files.\n")
				if err := d.gh.comment(ctx, rc.Upstream, p.Number, sb.String()); err != nil {
					d.log.Warn("commenting CI result", "pr", p.Number, "err", err.Error())
				}
			}
		}
	}
}

// ciVerdict returns ci-passed, ci-failed, or "" while CI hasn't run (no runs,
// or all skipped: not approved yet) or is still running.
func ciVerdict(runs []checkRun) (string, []checkRun) {
	var failed []checkRun
	ran := false
	for _, r := range runs {
		if r.Status != "completed" {
			return "", nil
		}
		switch r.Conclusion {
		case "skipped", "neutral":
		case "success":
			ran = true
		default: // failure, timed_out, cancelled, action_required, stale
			ran = true
			failed = append(failed, r)
		}
	}
	switch {
	case !ran:
		return "", nil
	case len(failed) > 0:
		return labelCIFailed, failed
	}
	return labelCIPassed, nil
}

// step advances the build in progress, or starts the oldest approved one.
func (d *dispatcher) step(ctx context.Context) error {
	jobs, err := d.kube.listJobs(ctx, lblBuild+","+lblFinished+"!=true")
	if err != nil {
		return fmt.Errorf("listing build jobs: %w", err)
	}
	if len(jobs) > 0 {
		return d.advance(ctx, jobs)
	}
	if d.cfg.inBlackout(d.now()) {
		return nil
	}
	return d.startNext(ctx)
}

// advance moves the build that jobs belong to on by one step, if its
// current step has finished.
func (d *dispatcher) advance(ctx context.Context, jobs []job) error {
	ids := map[string]bool{}
	for _, j := range jobs {
		ids[j.Metadata.Labels[lblBuild]] = true
	}
	if len(ids) > 1 {
		d.log.Warn("more than one unfinished build; advancing each", "builds", len(ids))
	}
	for id := range ids {
		var cur job
		curIdx := -1
		for _, j := range jobs {
			if j.Metadata.Labels[lblBuild] != id {
				continue
			}
			if i := slices.Index(steps, j.Metadata.Labels[lblStep]); i > curIdx {
				cur, curIdx = j, i
			}
		}
		if curIdx < 0 {
			continue
		}
		b, err := buildFromJob(cur)
		if err != nil {
			return err
		}
		step := steps[curIdx]
		switch cur.state() {
		case "running":
			continue
		case "failed":
			if err := d.stepFailed(ctx, b, step, cur); err != nil {
				return err
			}
		case "succeeded":
			d.log.Info("step done", "build", b.ID, "step", step)
			if err := d.deleteToken(ctx, b, step); err != nil {
				return err
			}
			if step == buildtoken.StepVerify {
				if err := d.finish(ctx, b, true); err != nil {
					return err
				}
				continue
			}
			if err := d.startStep(ctx, b, steps[curIdx+1]); err != nil {
				return d.fail(ctx, b, "couldn't start the "+steps[curIdx+1]+" step: "+err.Error())
			}
		}
	}
	return nil
}

func (d *dispatcher) stepFailed(ctx context.Context, b build, step string, j job) error {
	container, code, err := d.kube.failedContainer(ctx, j.Metadata.Name)
	if err != nil {
		d.log.Warn("reading the failed pod", "build", b.ID, "err", err.Error())
	}
	logs := fmt.Sprintf("`kubectl -n %s logs job/%s --all-containers`", d.cfg.Namespace, j.Metadata.Name)
	reason := j.failReason()
	d.log.Info("step failed", "build", b.ID, "step", step, "container", container, "exit", code, "reason", reason)
	if err := d.deleteToken(ctx, b, step); err != nil {
		return err
	}
	switch {
	case step == buildtoken.StepVerify && container == "scan":
		return d.fail(ctx, b, "The secret scan of the branch found something, or couldn't run, so no PR was opened. See "+logs+".")
	case step == buildtoken.StepVerify:
		// The tests failed or timed out: open the PR anyway, marked, so the
		// work can be looked at.
		return d.finish(ctx, b, false)
	case step == buildtoken.StepBuild && code == 3:
		return d.fail(ctx, b, "The builder stopped and explained why in FAMILIAR-BLOCKED.md (a new dependency, or something unclear in the design). See "+logs+".")
	case step == buildtoken.StepBuild && code == 5:
		return d.fail(ctx, b, "The secret scan before the push found something, so nothing was pushed. See "+logs+".")
	case step == buildtoken.StepBuild && code == 6:
		return d.fail(ctx, b, "The agent stopped with an error before committing anything (the model API refused or failed, for example). The last line of its output is in "+logs+".")
	case step == buildtoken.StepBuild && code == 4:
		return d.fail(ctx, b, "The builder made no commits. See "+logs+".")
	case reason == "DeadlineExceeded":
		return d.fail(ctx, b, "The "+step+" step ran out of time. See "+logs+".")
	}
	return d.fail(ctx, b, fmt.Sprintf("The %s step failed (exit %d). See %s.", step, code, logs))
}

var designLineRe = regexp.MustCompile(`(?m)^Design:\s*(docs/designs/[A-Za-z0-9][A-Za-z0-9._/-]*\.md)\s*$`)

// startNext starts the oldest approved issue, across the allowed repos.
func (d *dispatcher) startNext(ctx context.Context) error {
	type cand struct {
		repo repoConfig
		is   issue
	}
	var best *cand
	for _, rc := range d.cfg.Repos {
		issues, err := d.gh.approvedIssues(ctx, rc.Upstream)
		if err != nil {
			d.log.Warn("listing approved issues", "repo", rc.Upstream, "err", err.Error())
			continue
		}
		for _, is := range issues {
			if is.PullRequest != nil {
				continue
			}
			if !strings.EqualFold(is.User.Login, d.cfg.Owner) {
				d.log.Info("ignored: issue not opened by the owner", "repo", rc.Upstream, "issue", is.Number, "author", is.User.Login)
				continue
			}
			who, err := d.gh.labelledBy(ctx, rc.Upstream, is.Number, labelApproved)
			if err != nil {
				d.log.Warn("reading the timeline", "repo", rc.Upstream, "issue", is.Number, "err", err.Error())
				continue
			}
			if !strings.EqualFold(who, d.cfg.Owner) {
				d.log.Info("ignored: build-approved not added by the owner", "repo", rc.Upstream, "issue", is.Number, "by", who)
				continue
			}
			if best == nil || is.CreatedAt < best.is.CreatedAt {
				best = &cand{rc, is}
			}
			break // oldest valid one per repo
		}
	}
	if best == nil {
		return nil
	}
	return d.start(ctx, best.repo, best.is)
}

func (d *dispatcher) start(ctx context.Context, rc repoConfig, is issue) error {
	refuse := func(msg string) error {
		d.log.Info("refused", "repo", rc.Upstream, "issue", is.Number, "why", msg)
		if err := d.gh.comment(ctx, rc.Upstream, is.Number, "**familiar builder:** not started. "+msg); err != nil {
			return err
		}
		d.gh.removeLabel(ctx, rc.Upstream, is.Number, labelRunning)
		if err := d.gh.removeLabel(ctx, rc.Upstream, is.Number, labelApproved); err != nil {
			return err
		}
		return d.gh.addLabels(ctx, rc.Upstream, is.Number, labelFailed)
	}
	m := designLineRe.FindStringSubmatch(is.Body)
	if m == nil || strings.Contains(m[1], "..") {
		return refuse("The issue needs a line `Design: docs/designs/<name>.md` naming the design doc.")
	}
	doc := m[1]
	sha, err := d.gh.defaultBranchSHA(ctx, rc.Upstream)
	if err != nil {
		return fmt.Errorf("default branch of %s: %w", rc.Upstream, err)
	}
	if _, err := d.gh.file(ctx, rc.Upstream, doc, sha); err != nil {
		if errors.Is(err, errNoFile) {
			return refuse(fmt.Sprintf("`%s` isn't on the default branch (%s). Merge the design doc first.", doc, sha[:12]))
		}
		return err
	}
	gomod, err := d.gh.file(ctx, rc.Upstream, "go.mod", sha)
	if errors.Is(err, errNoFile) {
		return refuse("Only Go repositories are supported so far, and there's no go.mod at the root.")
	}
	if err != nil {
		return err
	}
	minor := goMinor(gomod)
	img, ok := d.cfg.Images[minor]
	if !ok {
		return refuse(fmt.Sprintf("go.mod asks for Go %s, and there's no builder image for it.", orUnknown(minor)))
	}
	base, err := d.gh.defaultBranch(ctx, rc.Upstream)
	if err != nil {
		return err
	}
	_, repoName, _ := strings.Cut(rc.Upstream, "/")
	stale, err := d.gh.forkMissesWorkflows(ctx, rc.Upstream, rc.ForkOwner, base, sha)
	if err != nil {
		return fmt.Errorf("comparing the fork: %w", err)
	}
	if stale {
		return refuse(fmt.Sprintf("The fork is missing upstream's changes to `.github/workflows/`, and the builder's push App may not carry them (it has no workflows permission, on purpose). Sync it with **Sync fork** on https://github.com/%s/%s, then add `%s` again.", rc.ForkOwner, repoName, labelApproved))
	}
	n := strconv.FormatInt(d.now().Unix(), 36)
	b := build{
		ID:        idPart(repoName, 20) + "-" + strconv.Itoa(is.Number) + "-" + n,
		Upstream:  rc.Upstream,
		ForkOwner: rc.ForkOwner,
		Issue:     is.Number,
		SHA:       sha,
		Doc:       doc,
		Branch:    "familiar/build-" + strconv.Itoa(is.Number) + "-" + n,
		Image:     img,
	}
	d.log.Info("build starting", "build", b.ID, "repo", b.Upstream, "issue", b.Issue, "sha", sha, "doc", doc, "go", minor)
	if err := d.gh.addLabels(ctx, rc.Upstream, is.Number, labelRunning); err != nil {
		return err
	}
	for _, l := range []string{labelFailed, labelPROpen} {
		d.gh.removeLabel(ctx, rc.Upstream, is.Number, l)
	}
	if err := d.startStep(ctx, b, buildtoken.StepPrefetch); err != nil {
		return d.fail(ctx, b, "couldn't start the prefetch step: "+err.Error())
	}
	return d.gh.comment(ctx, rc.Upstream, is.Number, fmt.Sprintf(
		"**familiar builder:** build `%s` started from %s, implementing `%s`. Steps: prefetch, build, verify. A PR from `%s:%s` follows if it gets that far.",
		b.ID, sha[:12], doc, b.ForkOwner, b.Branch))
}

func (d *dispatcher) deadline(step string) int {
	switch step {
	case buildtoken.StepPrefetch:
		return d.cfg.PrefetchDeadline
	case buildtoken.StepBuild:
		return d.cfg.BuildDeadline
	}
	return d.cfg.VerifyDeadline
}

func tokenSecret(b build, step string) string { return jobName(b.ID, step) + "-token" }

func (d *dispatcher) startStep(ctx context.Context, b build, step string) error {
	deadline := d.deadline(step)
	tok, err := buildtoken.Sign(d.key, buildtoken.Claims{Build: b.ID, Forge: "github", Upstream: b.Upstream,
		Push: b.push(), Branch: b.Branch, Step: step, Base: b.SHA, Exp: d.now().Add(time.Duration(deadline+300) * time.Second).Unix()})
	if err != nil {
		return err
	}
	sec := tokenSecret(b, step)
	if err := d.kube.createSecret(ctx, sec, map[string]string{lblBuild: b.ID, lblStep: step}, map[string]string{"token": tok}); err != nil {
		return fmt.Errorf("token secret: %w", err)
	}
	if err := d.kube.createJob(ctx, d.jobSpec(b, step, sec, deadline)); err != nil {
		d.kube.deleteSecret(ctx, sec)
		return fmt.Errorf("job: %w", err)
	}
	d.log.Info("step started", "build", b.ID, "step", step, "job", jobName(b.ID, step))
	return nil
}

func (d *dispatcher) deleteToken(ctx context.Context, b build, step string) error {
	return d.kube.deleteSecret(ctx, tokenSecret(b, step))
}

// markFinished labels the build's Jobs so they are no longer "in progress";
// their TTL removes them (and their logs) a day later.
func (d *dispatcher) markFinished(ctx context.Context, b build) error {
	jobs, err := d.kube.listJobs(ctx, lblBuild+"="+b.ID)
	if err != nil {
		return err
	}
	for _, j := range jobs {
		if err := d.kube.labelJob(ctx, j.Metadata.Name, map[string]string{lblFinished: "true"}); err != nil {
			return err
		}
		d.kube.deleteSecret(ctx, tokenSecret(b, j.Metadata.Labels[lblStep]))
	}
	return nil
}

func (d *dispatcher) fail(ctx context.Context, b build, msg string) error {
	d.log.Info("build failed", "build", b.ID, "why", msg)
	if err := d.markFinished(ctx, b); err != nil {
		return err
	}
	if err := d.gh.comment(ctx, b.Upstream, b.Issue, fmt.Sprintf("**familiar builder:** build `%s` failed. %s\n\nAdd `%s` again to retry.", b.ID, msg, labelApproved)); err != nil {
		return err
	}
	d.gh.removeLabel(ctx, b.Upstream, b.Issue, labelRunning)
	d.gh.removeLabel(ctx, b.Upstream, b.Issue, labelApproved)
	return d.gh.addLabels(ctx, b.Upstream, b.Issue, labelFailed)
}

// finish checks the branch's diff without running anything, then opens the PR.
func (d *dispatcher) finish(ctx context.Context, b build, verified bool) error {
	cmp, err := d.gh.compare(ctx, b.Upstream, b.SHA, b.ForkOwner, b.Branch)
	if err != nil {
		return fmt.Errorf("comparing %s: %w", b.Branch, err)
	}
	if why := d.checkDiff(cmp); why != "" {
		return d.fail(ctx, b, "The diff check refused the branch: "+why+" No PR was opened.")
	}
	base, err := d.gh.defaultBranch(ctx, b.Upstream)
	if err != nil {
		return err
	}
	title := fmt.Sprintf("Implement %s (#%d)", strings.TrimSuffix(b.Doc[strings.LastIndex(b.Doc, "/")+1:], ".md"), b.Issue)
	num, url, err := d.gh.openPR(ctx, b.Upstream, base, b.ForkOwner+":"+b.Branch, title, d.prBody(b, cmp, verified))
	if err != nil {
		return fmt.Errorf("opening the PR: %w", err)
	}
	vl := labelVerifyOK
	if !verified {
		vl = labelVerifyNo
	}
	if err := d.gh.addLabels(ctx, b.Upstream, num, vl); err != nil {
		d.log.Warn("labelling the PR", "pr", num, "err", err.Error())
	}
	if err := d.markFinished(ctx, b); err != nil {
		return err
	}
	d.log.Info("pr opened", "build", b.ID, "pr", num, "verified", verified, "files", len(cmp.Files))
	if err := d.gh.comment(ctx, b.Upstream, b.Issue, fmt.Sprintf("**familiar builder:** build `%s` opened %s (verify %s).", b.ID, url, map[bool]string{true: "passed", false: "**failed**"}[verified])); err != nil {
		return err
	}
	d.gh.removeLabel(ctx, b.Upstream, b.Issue, labelRunning)
	d.gh.removeLabel(ctx, b.Upstream, b.Issue, labelApproved)
	return d.gh.addLabels(ctx, b.Upstream, b.Issue, labelPROpen)
}

// checkDiff returns why the branch is refused, or "".
func (d *dispatcher) checkDiff(c *comparison) string {
	if c.Status != "ahead" || c.AheadBy == 0 {
		return fmt.Sprintf("the branch is %q of the base, not only ahead of it.", c.Status)
	}
	if len(c.Files) > d.cfg.MaxChangedFiles || len(c.Files) >= 250 {
		return fmt.Sprintf("%d files changed, more than %d.", len(c.Files), d.cfg.MaxChangedFiles)
	}
	lines := 0
	for _, f := range c.Files {
		lines += f.Additions + f.Deletions
		for _, p := range []string{f.Filename, f.PreviousFilename} {
			if p != "" && d.cfg.denied(p) {
				return fmt.Sprintf("it changes `%s`, which the builder may not touch.", p)
			}
		}
	}
	if lines > d.cfg.MaxChangedLines {
		return fmt.Sprintf("%d lines changed, more than %d.", lines, d.cfg.MaxChangedLines)
	}
	return ""
}

func (d *dispatcher) prBody(b build, c *comparison, verified bool) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "Implements [`%s`](https://github.com/%s/blob/%s/%s).\n\nCloses #%d.\n\n", b.Doc, b.Upstream, b.SHA, b.Doc, b.Issue)
	fmt.Fprintf(&sb, "Built by familiar's builder (Claude Code in a sandboxed Job, no network but the model) from %s, build `%s`. Its commits:\n\n", b.SHA[:12], b.ID)
	for _, cm := range c.Commits {
		first, _, _ := strings.Cut(cm.Commit.Message, "\n")
		fmt.Fprintf(&sb, "- %s\n", strings.TrimSpace(first))
	}
	if verified {
		sb.WriteString("\n**Verify:** the repository's checks passed on a fresh clone of this branch.\n")
	} else {
		sb.WriteString("\n**Verify: failed.** The repository's checks failed or timed out on a fresh clone of this branch; see the build's Job logs.\n")
	}
	sb.WriteString("\nCI runs once the owner adds the `ci-approved` label. Review this like any outside contribution.\n")
	return sb.String()
}

var goLineRe = regexp.MustCompile(`(?m)^go\s+(1\.[0-9]+)(\.[0-9]+)?\s*$`)

// goMinor returns the Go minor version go.mod asks for, e.g. "1.26".
func goMinor(gomod []byte) string {
	m := goLineRe.FindSubmatch(gomod)
	if m == nil {
		return ""
	}
	return string(m[1])
}

func orUnknown(s string) string {
	if s == "" {
		return "(no go line)"
	}
	return s
}

var nonID = regexp.MustCompile(`[^a-z0-9]+`)

func idPart(s string, max int) string {
	s = strings.Trim(nonID.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if len(s) > max {
		s = strings.TrimRight(s[:max], "-")
	}
	if s == "" {
		s = "repo"
	}
	return s
}

func isOID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}
