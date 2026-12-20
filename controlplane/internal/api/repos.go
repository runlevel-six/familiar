// SPDX-License-Identifier: Apache-2.0

package api

// Repository reads in conversations (X-4, ADR-0020). The repo-read broker
// holds the policy's GitHub repositories, never a list of its own, and asks
// here which of them an execution may read. Each read is still decided on
// /b/decide (action repo.read, resource repo:<id>); this listing only spares
// the model repositories it could never read.

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/runlevel-six/familiar/controlplane/internal/audit"
	"github.com/runlevel-six/familiar/controlplane/internal/identity"
	"github.com/runlevel-six/familiar/controlplane/internal/policy"
)

// RepoReadAction is the action every repository read is decided for.
const RepoReadAction = "repo.read"

type repoListing struct {
	ID            string `json:"id"`
	Upstream      string `json:"upstream"`
	DefaultBranch string `json:"default_branch"`
	ContextClass  string `json:"context_class"`
	Private       bool   `json:"private,omitempty"`
}

// brokerRepos: POST /b/repos, for a broker whose domain includes repo.read.
// Without a token: every GitHub repository in the policy (what the broker
// keeps a copy of). With an execution's broker token: those the execution
// may read now (evaluated, not decided: nothing is read here). A listing
// that names a repository above the execution's class raises the class
// first, as a read would: even a private repository's name is private.
func (s *Service) brokerRepos(w http.ResponseWriter, r *http.Request) {
	br := s.brokerAuth(w, r)
	if br == nil {
		return
	}
	actor := "broker:" + br.Name
	if !policy.MatchAny(br.Actions, RepoReadAction) {
		s.refuse(audit.Event{Kind: "broker.refused", Actor: actor, Action: RepoReadAction, Reason: "action outside broker's domain"})
		fail(w, http.StatusForbidden, "action outside this broker's domain")
		return
	}
	var in struct {
		ExecutionToken string `json:"execution_token"`
	}
	if !decode(w, r, &in) {
		return
	}
	var github []policy.Repo
	for _, repo := range s.Policy.Repos() {
		if strings.HasPrefix(repo.Upstream, "github:") {
			github = append(github, repo)
		}
	}
	out := []repoListing{}
	listing := func(repo policy.Repo) repoListing {
		return repoListing{ID: repo.ID, Upstream: repo.Upstream, DefaultBranch: repo.DefaultBranch, ContextClass: repo.ContextClass, Private: repo.Private}
	}
	if in.ExecutionToken == "" {
		for _, repo := range github {
			out = append(out, listing(repo))
		}
		writeJSON(w, 200, map[string]any{"repos": out, "policy_version": s.Policy.Version()})
		return
	}
	c, err := s.Tokens.Verify(in.ExecutionToken, identity.AudBroker, s.now())
	if err != nil {
		fail(w, http.StatusForbidden, "invalid execution token")
		return
	}
	live, err := s.Ctl.Live(r.Context(), c.Fence)
	if err != nil || live != c.Assignment || !s.currentEpoch(r, c) {
		fail(w, http.StatusForbidden, "execution not live")
		return
	}
	a, err := s.Ctl.Get(r.Context(), c.Assignment)
	if err != nil || a.Project != c.Project {
		fail(w, 500, "internal error")
		return
	}
	for _, repo := range github {
		// Another project's repository only under the owner's approval for
		// this conversation, decided as that project's (ADR-0025).
		project := a.Project
		if repo.Project != a.Project {
			if p := s.grantedRepoProject(r, a, RepoReadAction, map[string]any{"id": "repo:" + repo.ID}); p != "" {
				project = p
			}
		}
		d := s.Policy.Evaluate(&policy.Request{
			Principal:  policy.Principal{ExecutionID: strconv.FormatInt(c.Fence, 10), ProjectID: project, Authenticated: true},
			Assignment: policy.Assignment{ID: a.ID, ResponsibilityID: a.Responsibility, Actions: a.Scope.Actions, Resources: a.Scope.Resources, Namespaces: a.Scope.Namespaces},
			TemplateID: c.Template, Action: RepoReadAction, Resource: map[string]any{"id": "repo:" + repo.ID},
			ContextClass: effectiveClass(a.ContextClass, ""),
		})
		if d.Outcome == policy.Allow {
			out = append(out, listing(repo))
		}
	}
	top := a.ContextClass
	for _, l := range out {
		if policy.ClassRank(l.ContextClass) > policy.ClassRank(top) {
			top = l.ContextClass
		}
	}
	if top != a.ContextClass {
		after, err := s.Ctl.RaiseClass(r.Context(), a.ID, top)
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		s.Audit.Emit(audit.Event{Kind: "assignment.class_raised", Actor: actor, Assignment: a.ID, Execution: c.Fence,
			Outcome: a.ContextClass + "->" + after, Reason: "repository listing"})
		s.changed(a.ID)
	}
	writeJSON(w, 200, map[string]any{"repos": out, "policy_version": s.Policy.Version()})
}
