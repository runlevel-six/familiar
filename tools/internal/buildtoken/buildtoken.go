// SPDX-License-Identifier: Apache-2.0

// Package buildtoken signs and checks the per-build tokens of Phase 4
// (DESIGN §9.1a). The dispatcher signs one for each step of a build; the
// forge broker checks it on every git request. A token is a capability, not
// a secret worth much: it names one repository to read, one to push to, one
// branch, one step, and it expires with the step: its deadline (at most an
// hour), plus the 15 minutes the step may wait for a node, plus 5.
//
// Format: "v1." + base64url(JSON claims) + "." + base64url(HMAC-SHA256).
package buildtoken

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Steps of a build (DESIGN §9.1a). Only Build may push.
const (
	StepPrefetch = "prefetch"
	StepBuild    = "build"
	StepVerify   = "verify"
)

// MinKeyBytes is the shortest HMAC key accepted.
const MinKeyBytes = 32

// Claims are what a token grants.
type Claims struct {
	Build    string `json:"build"`    // e.g. "stormkeep-12-1": shown in audit lines
	Forge    string `json:"forge"`    // "github" or "gitea"
	Upstream string `json:"upstream"` // owner/repo: read only
	Push     string `json:"push"`     // owner/repo the branch goes to (a fork on GitHub)
	Branch   string `json:"branch"`   // the one branch Push may receive, without refs/heads/
	Step     string `json:"step"`
	Exp      int64  `json:"exp"` // Unix seconds
	// Base is the commit the build started from. When set, forge-broker
	// recreates the commits pushed on top of it through GitHub's API, which
	// signs them (D45 follow-up).
	Base string `json:"base,omitempty"`
}

var (
	repoRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*/[A-Za-z0-9][A-Za-z0-9._-]*$`)
	branchRe = regexp.MustCompile(`^familiar/build-[a-z0-9][a-z0-9-]{0,80}$`)
	buildRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,80}$`)
	oidRe    = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
)

// Validate checks the claims' shape. Sign and Verify both call it.
func (c Claims) Validate() error {
	switch {
	case !buildRe.MatchString(c.Build):
		return errors.New("build: bad id")
	case c.Forge != "github" && c.Forge != "gitea":
		return errors.New("forge must be github or gitea")
	case !repoRe.MatchString(c.Upstream) || strings.Contains(c.Upstream, ".."):
		return errors.New("upstream: not owner/repo")
	case !repoRe.MatchString(c.Push) || strings.Contains(c.Push, ".."):
		return errors.New("push: not owner/repo")
	case !branchRe.MatchString(c.Branch):
		return errors.New("branch must match familiar/build-*")
	case c.Step != StepPrefetch && c.Step != StepBuild && c.Step != StepVerify:
		return errors.New("step must be prefetch, build or verify")
	case c.Exp <= 0:
		return errors.New("exp missing")
	case c.Base != "" && !oidRe.MatchString(c.Base):
		return errors.New("base: not a commit SHA")
	}
	return nil
}

// Sign returns a token for c.
func Sign(key []byte, c Claims) (string, error) {
	if len(key) < MinKeyBytes {
		return "", fmt.Errorf("key shorter than %d bytes", MinKeyBytes)
	}
	if err := c.Validate(); err != nil {
		return "", err
	}
	body, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	p := base64.RawURLEncoding.EncodeToString(body)
	return "v1." + p + "." + base64.RawURLEncoding.EncodeToString(mac(key, p)), nil
}

// Errors from Verify. ErrExpired is separate so the broker can say so.
var (
	ErrMalformed = errors.New("malformed token")
	ErrSignature = errors.New("bad signature")
	ErrExpired   = errors.New("token expired")
)

// Verify checks tok's signature and expiry and returns its claims.
func Verify(key []byte, tok string, now time.Time) (Claims, error) {
	var c Claims
	if len(key) < MinKeyBytes {
		return c, fmt.Errorf("key shorter than %d bytes", MinKeyBytes)
	}
	rest, ok := strings.CutPrefix(tok, "v1.")
	if !ok {
		return c, ErrMalformed
	}
	p, s, ok := strings.Cut(rest, ".")
	if !ok || p == "" || s == "" {
		return c, ErrMalformed
	}
	sig, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return c, ErrMalformed
	}
	if !hmac.Equal(sig, mac(key, p)) {
		return c, ErrSignature
	}
	body, err := base64.RawURLEncoding.DecodeString(p)
	if err != nil {
		return c, ErrMalformed
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return Claims{}, ErrMalformed
	}
	if err := c.Validate(); err != nil {
		return Claims{}, fmt.Errorf("%w: %v", ErrMalformed, err)
	}
	if now.Unix() >= c.Exp {
		return Claims{}, ErrExpired
	}
	return c, nil
}

func mac(key []byte, payload string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte("familiar-buildtoken-v1\x00"))
	m.Write([]byte(payload))
	return m.Sum(nil)
}
