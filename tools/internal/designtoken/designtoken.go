// SPDX-License-Identifier: Apache-2.0

// Package designtoken signs and checks the tokens that let the drafts service
// publish one design document through forge-broker (D49). drafts signs one
// when the owner clicks Open PR; forge-broker checks it before committing.
//
// A token names one fork, one path under docs/designs/, one branch and the
// SHA-256 of the exact content, and expires within minutes, so it can't be
// replayed with other text or for another repository. Its key is not the
// build-token key: neither service can mint the other's tokens.
//
// Format: "d1." + base64url(JSON claims) + "." + base64url(HMAC-SHA256).
package designtoken

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// MinKeyBytes is the shortest HMAC key accepted.
const MinKeyBytes = 32

// Claims are what a token grants.
type Claims struct {
	Draft    string `json:"draft"`    // shown in audit lines, e.g. "stormkeep/almanac/v3"
	Upstream string `json:"upstream"` // owner/repo the PR will target (not written to)
	Fork     string `json:"fork"`     // owner/repo the branch goes to
	Path     string `json:"path"`     // docs/designs/<slug>.md
	Branch   string `json:"branch"`   // familiar/design-<slug>
	SHA256   string `json:"sha256"`   // hex SHA-256 of the content
	Exp      int64  `json:"exp"`      // Unix seconds
}

var (
	repoRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*/[A-Za-z0-9][A-Za-z0-9._-]*$`)
	slugRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	draftRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,160}$`)
	hexRe   = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Slug returns the slug of a design path, or "" if it isn't one.
func Slug(path string) string {
	s, ok := strings.CutPrefix(path, "docs/designs/")
	if !ok {
		return ""
	}
	s, ok = strings.CutSuffix(s, ".md")
	if !ok || !slugRe.MatchString(s) {
		return ""
	}
	return s
}

// Validate checks the claims' shape. Sign and Verify both call it.
func (c Claims) Validate() error {
	slug := Slug(c.Path)
	switch {
	case !draftRe.MatchString(c.Draft) || strings.Contains(c.Draft, ".."):
		return errors.New("draft: bad id")
	case !repoRe.MatchString(c.Upstream) || strings.Contains(c.Upstream, ".."):
		return errors.New("upstream: not owner/repo")
	case !repoRe.MatchString(c.Fork) || strings.Contains(c.Fork, ".."):
		return errors.New("fork: not owner/repo")
	case slug == "":
		return errors.New("path must be docs/designs/<slug>.md")
	case c.Branch != "familiar/design-"+slug:
		return errors.New("branch must be familiar/design-<slug> for the path's slug")
	case !hexRe.MatchString(c.SHA256):
		return errors.New("sha256: not a hex digest")
	case c.Exp <= 0:
		return errors.New("exp missing")
	}
	return nil
}

// Sum is the digest a token binds content to.
func Sum(content []byte) string {
	h := sha256.Sum256(content)
	return hex.EncodeToString(h[:])
}

func mac(key []byte, payload string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte("familiar-design-token\x00" + payload))
	return m.Sum(nil)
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
	return "d1." + p + "." + base64.RawURLEncoding.EncodeToString(mac(key, p)), nil
}

// Errors from Verify.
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
	rest, ok := strings.CutPrefix(tok, "d1.")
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
