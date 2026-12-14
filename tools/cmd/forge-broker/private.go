// SPDX-License-Identifier: Apache-2.0

package main

// Private GitHub repositories (X-3). A build on one carries private context,
// which the policy lets reach destination forge:github-private only. Its
// branch goes in the private repository itself, not a fork: GitHub refuses a
// pull request whose head is a private fork in another account the PR App
// can't read (ADR-0018, amended). That is safe only while the owner's
// repository is private, and the owner can change that on GitHub at any time,
// so the broker asks GitHub, with the read-only App, before each operation
// (the answer is kept for a minute).

import (
	"context"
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
	http      *http.Client
	now       func() time.Time

	mu   sync.Mutex
	seen map[string]time.Time // lower-case owner/name -> confirmed at
}

func newPrivacyCheck(read tokenSource, githubAPI string, c *http.Client, now func() time.Time) *privacyCheck {
	return &privacyCheck{read: read, githubAPI: githubAPI, http: c, now: now, seen: map[string]time.Time{}}
}

// confirm returns nil only if GitHub says owner/name is private.
func (p *privacyCheck) confirm(ctx context.Context, owner, name string) error {
	key := strings.ToLower(owner + "/" + name)
	p.mu.Lock()
	at, ok := p.seen[key]
	p.mu.Unlock()
	if ok && p.now().Sub(at) < privacyTTL {
		return nil
	}
	var up struct {
		Private bool `json:"private"`
	}
	tok, err := p.read.InstallationToken(ctx, owner)
	if err == nil {
		err = apiCaller(ctx, p.http, p.githubAPI, tok)(http.MethodGet, "/repos/"+owner+"/"+name, nil, &up)
	}
	if err != nil {
		return fmt.Errorf("reading %s/%s: %w", owner, name, err)
	}
	if !up.Private {
		return fmt.Errorf("%s/%s is not private", owner, name)
	}
	p.mu.Lock()
	p.seen[key] = p.now()
	p.mu.Unlock()
	return nil
}
