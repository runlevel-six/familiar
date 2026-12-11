// SPDX-License-Identifier: Apache-2.0

// Package worktoken signs and checks the per-session tokens of the front
// door (DESIGN §9.6, D68). The session service signs one for each session
// and the supervisor passes it to the work-repo broker as an MCP
// Authorization header. The broker derives everything from it: the work
// repository (work/<project>), the item directory, the session branch and
// what the profile may read and write. The model never names any of them.
//
// Format: "w1." + base64url(JSON claims) + "." + base64url(HMAC-SHA256),
// with a domain separator of its own, so neither a build token (v1.) nor a
// design token can pass for one, even under the same key.
package worktoken

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Profiles a token may name.
const (
	ProfilePlan     = "plan"
	ProfileDesign   = "design"   // milestone 2
	ProfileResearch = "research" // milestone 3
)

var profiles = []string{ProfilePlan, ProfileDesign, ProfileResearch}

// MinKeyBytes is the shortest HMAC key accepted.
const MinKeyBytes = 32

// MaxLifetime is the longest a token may be valid for, counted from the
// moment it is checked: a token claiming more is refused, so a leaked key
// can't mint long-lived ones. The supervisor gets a fresh token at every
// session start and resume.
const MaxLifetime = 24 * time.Hour

// Claims are what a token grants.
type Claims struct {
	Session string `json:"session"` // the session id: branch session/<id>, handoffs/<id>.md
	Project string `json:"project"` // the registry's name; the repository is work/<project>
	Item    string `json:"item"`    // items/<item>/: <YYYY-MM-DD>-<slug>
	Profile string `json:"profile"`
	Exp     int64  `json:"exp"` // Unix seconds
}

var (
	sessionRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{7,63}$`)
	projectRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	itemRe    = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}-[a-z0-9][a-z0-9-]{0,59}$`)
)

// Validate checks the claims' shape. Sign and Verify both call it.
func (c Claims) Validate() error {
	switch {
	case !sessionRe.MatchString(c.Session):
		return errors.New("session: bad id")
	case !projectRe.MatchString(c.Project) || strings.HasPrefix(c.Project, "_"):
		return errors.New("project: bad name")
	case !itemRe.MatchString(c.Item):
		return errors.New("item: want <YYYY-MM-DD>-<slug>")
	case !slices.Contains(profiles, c.Profile):
		return errors.New("profile: unknown")
	case c.Exp <= 0:
		return errors.New("exp missing")
	}
	if _, err := time.Parse(time.DateOnly, c.Item[:10]); err != nil {
		return errors.New("item: not a date")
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
	return "w1." + p + "." + base64.RawURLEncoding.EncodeToString(mac(key, p)), nil
}

// Errors from Verify.
var (
	ErrMalformed = errors.New("malformed token")
	ErrSignature = errors.New("bad signature")
	ErrExpired   = errors.New("token expired")
	ErrTooLong   = errors.New("token valid for longer than allowed")
)

// Verify checks tok's signature and expiry and returns its claims.
func Verify(key []byte, tok string, now time.Time) (Claims, error) {
	var c Claims
	if len(key) < MinKeyBytes {
		return c, fmt.Errorf("key shorter than %d bytes", MinKeyBytes)
	}
	rest, ok := strings.CutPrefix(tok, "w1.")
	if !ok {
		return c, ErrMalformed
	}
	p, s, ok := strings.Cut(rest, ".")
	if !ok || p == "" || s == "" || strings.Contains(s, ".") {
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
	if c.Exp > now.Add(MaxLifetime).Unix() {
		return Claims{}, ErrTooLong
	}
	return c, nil
}

func mac(key []byte, payload string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte("familiar-worktoken-v1\x00"))
	m.Write([]byte(payload))
	return m.Sum(nil)
}
