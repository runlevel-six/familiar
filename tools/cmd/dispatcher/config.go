// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"
)

// config is the dispatcher's ConfigMap (DESIGN §9.1a). Nothing in it is
// secret; the keys are files named by environment variables.
type config struct {
	Owner        string            `json:"owner"`          // the GitHub login whose label and issue approve a build
	Namespace    string            `json:"namespace"`      // familiar-build
	BrokerURL    string            `json:"broker_url"`     // forge-broker, as the Jobs reach it
	ModelGateURL string            `json:"model_gate_url"` // the builder role
	Images       map[string]string `json:"images"`         // Go minor version ("1.26") -> builder image by digest
	WorkspacePVC string            `json:"workspace_pvc"`
	PollSeconds  int               `json:"poll_seconds"`
	// Builds don't start between these UTC times (HH:MM), the backup window.
	Blackout [2]string `json:"blackout_utc"`

	PrefetchDeadline int `json:"prefetch_deadline_seconds"`
	BuildDeadline    int `json:"build_deadline_seconds"`
	VerifyDeadline   int `json:"verify_deadline_seconds"`

	MaxChangedFiles int      `json:"max_changed_files"`
	MaxChangedLines int      `json:"max_changed_lines"`
	DenyPaths       []string `json:"deny_paths"` // a prefix ending in "/" is a directory; anything else is one file

	Repos []repoConfig `json:"repos"`
}

type repoConfig struct {
	Upstream  string `json:"upstream"`   // owner/repo on GitHub
	ForkOwner string `json:"fork_owner"` // the forks org
	// Verify is the shell command that checks the repository, run by the
	// build step (for the agent to fix) and by the verify step. It is ours,
	// from this ConfigMap, never from the repository.
	Verify string `json:"verify"`
}

var (
	ownerRepoRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9][A-Za-z0-9._-]*$`)
	loginRe     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*$`)
	goMinorRe   = regexp.MustCompile(`^1\.[0-9]+$`)
	hhmmRe      = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)
)

func loadConfig(path string) (*config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c config
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	return &c, c.validate()
}

func (c *config) validate() error {
	if !loginRe.MatchString(c.Owner) {
		return errors.New("owner: not a GitHub login")
	}
	if c.Namespace == "" || c.BrokerURL == "" || c.ModelGateURL == "" || c.WorkspacePVC == "" {
		return errors.New("namespace, broker_url, model_gate_url and workspace_pvc are required")
	}
	if len(c.Images) == 0 {
		return errors.New("images: none")
	}
	for v, img := range c.Images {
		if !goMinorRe.MatchString(v) || !strings.Contains(img, "@sha256:") {
			return fmt.Errorf("images: %q must be a Go minor version and an image by digest", v)
		}
	}
	for _, t := range c.Blackout {
		if !hhmmRe.MatchString(t) {
			return errors.New("blackout_utc: two HH:MM times")
		}
	}
	if c.PollSeconds < 30 {
		return errors.New("poll_seconds: at least 30")
	}
	if c.PrefetchDeadline <= 0 || c.BuildDeadline <= 0 || c.VerifyDeadline <= 0 {
		return errors.New("deadlines are required")
	}
	if c.BuildDeadline > 3600 {
		return errors.New("build_deadline_seconds: at most 3600, or a build could outlive its tokens")
	}
	if c.MaxChangedFiles <= 0 || c.MaxChangedLines <= 0 {
		return errors.New("max_changed_files and max_changed_lines are required")
	}
	if len(c.Repos) == 0 {
		return errors.New("repos: none")
	}
	seen := map[string]bool{}
	for _, r := range c.Repos {
		if !ownerRepoRe.MatchString(r.Upstream) || strings.Contains(r.Upstream, "..") {
			return fmt.Errorf("repos: %q is not owner/repo", r.Upstream)
		}
		if !loginRe.MatchString(r.ForkOwner) || strings.EqualFold(r.ForkOwner, c.Owner) {
			return fmt.Errorf("repos: %s: fork_owner must be the forks org, not the owner", r.Upstream)
		}
		if strings.TrimSpace(r.Verify) == "" {
			return fmt.Errorf("repos: %s: verify command required", r.Upstream)
		}
		if seen[strings.ToLower(r.Upstream)] {
			return fmt.Errorf("repos: %s listed twice", r.Upstream)
		}
		seen[strings.ToLower(r.Upstream)] = true
	}
	return nil
}

func (c *config) repo(upstream string) (repoConfig, bool) {
	for _, r := range c.Repos {
		if strings.EqualFold(r.Upstream, upstream) {
			return r, true
		}
	}
	return repoConfig{}, false
}

// inBlackout reports whether t falls in the window, which may cross midnight.
func (c *config) inBlackout(t time.Time) bool {
	mins := func(s string) int {
		var h, m int
		fmt.Sscanf(s, "%d:%d", &h, &m)
		return h*60 + m
	}
	from, to := mins(c.Blackout[0]), mins(c.Blackout[1])
	now := t.UTC().Hour()*60 + t.UTC().Minute()
	if from <= to {
		return now >= from && now < to
	}
	return now >= from || now < to
}

// denied reports whether a changed path is one the builder may not touch.
func (c *config) denied(path string) bool {
	for _, d := range c.DenyPaths {
		if strings.HasSuffix(d, "/") && strings.HasPrefix(path, d) {
			return true
		}
		if path == d {
			return true
		}
	}
	return false
}
