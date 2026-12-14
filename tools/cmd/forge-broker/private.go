// SPDX-License-Identifier: Apache-2.0

package main

// Private GitHub repositories (X-3). A build on one carries private context,
// which the policy lets reach destination forge:github-private only. That is
// safe only while both the owner's repository and its push copy on the forks
// org are private, and the owner can change that on GitHub at any time, so
// the broker asks GitHub, with the read-only App, before each operation (the
// answer is kept for a minute).

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// privacyTTL bounds how long a "private" answer is trusted.
const privacyTTL = time.Minute

type privacyCheck struct {
	read      tokenSource // the read-only App
	githubAPI string
	forksOrg  string
	http      *http.Client
	now       func() time.Time

	mu   sync.Mutex
	seen map[string]time.Time // lower-case owner/name -> confirmed at
}

func newPrivacyCheck(read tokenSource, githubAPI, forksOrg string, c *http.Client, now func() time.Time) *privacyCheck {
	return &privacyCheck{read: read, githubAPI: githubAPI, forksOrg: forksOrg, http: c, now: now, seen: map[string]time.Time{}}
}

// confirm returns nil only if GitHub says owner/name is private, and that
// the forks org's copy of the same name is private and a fork of it.
func (p *privacyCheck) confirm(ctx context.Context, owner, name string) error {
	key := strings.ToLower(owner + "/" + name)
	p.mu.Lock()
	at, ok := p.seen[key]
	p.mu.Unlock()
	if ok && p.now().Sub(at) < privacyTTL {
		return nil
	}
	type repo struct {
		Private  bool   `json:"private"`
		Fork     bool   `json:"fork"`
		FullName string `json:"full_name"`
		Parent   struct {
			FullName string `json:"full_name"`
		} `json:"parent"`
	}
	get := func(account, path string) (repo, error) {
		var r repo
		tok, err := p.read.InstallationToken(ctx, account)
		if err != nil {
			return r, err
		}
		return r, apiCaller(ctx, p.http, p.githubAPI, tok)(http.MethodGet, path, nil, &r)
	}
	up, err := get(owner, "/repos/"+owner+"/"+name)
	if err != nil {
		return fmt.Errorf("reading %s/%s: %w", owner, name, err)
	}
	if !up.Private {
		return fmt.Errorf("%s/%s is not private", owner, name)
	}
	work, err := get(p.forksOrg, "/repos/"+p.forksOrg+"/"+name)
	if err != nil {
		return fmt.Errorf("reading the push copy: %w", err)
	}
	switch {
	case !work.Private:
		return errors.New("the push copy is not private")
	case !work.Fork || !strings.EqualFold(work.Parent.FullName, owner+"/"+name):
		return fmt.Errorf("the push copy is not a fork of %s/%s", owner, name)
	}
	p.mu.Lock()
	p.seen[key] = p.now()
	p.mu.Unlock()
	return nil
}
