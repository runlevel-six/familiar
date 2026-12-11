// SPDX-License-Identifier: Apache-2.0

// Package webtoken signs and checks the per-session tokens the front door's
// web brokers take (milestone 3): web-search and web-read. The session
// service signs one for each session that may reach the web (research,
// design for one approved URL at a time, design-public), and the supervisor
// passes it to those brokers as an MCP Authorization header. A broker learns
// the session, item and profile from it; approvals for this item hang on it.
//
// It has a key of its own (web-token-key), not the work token's: the web
// brokers handle content from the internet, and anything that can check a
// work token can also make one for the work-repo broker. A domain separator
// of its own, too, so no other familiar token passes for one under any key.
//
// Format: "x1." + base64url(JSON claims) + "." + base64url(HMAC-SHA256).
package webtoken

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

// Profiles a token may name: only those that reach the web.
const (
	ProfileResearch     = "research"
	ProfileDesign       = "design" // one approved URL at a time, no search
	ProfileDesignPublic = "design-public"
)

var profiles = []string{ProfileResearch, ProfileDesign, ProfileDesignPublic}

// MinKeyBytes is the shortest HMAC key accepted.
const MinKeyBytes = 32

// MaxLifetime is the longest a token may be valid for, counted from the
// moment it is checked: a token claiming more is refused, so a leaked key
// can't mint long-lived ones. The supervisor gets a fresh token at every
// session start and resume.
const MaxLifetime = 24 * time.Hour

// Claims are what a token grants.
type Claims struct {
	Session string `json:"session"` // the session id
	Project string `json:"project"` // the registry's name
	Item    string `json:"item"`    // <YYYY-MM-DD>-<slug>: "for this item" approvals hang on it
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
	return "x1." + p + "." + base64.RawURLEncoding.EncodeToString(mac(key, p)), nil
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
	rest, ok := strings.CutPrefix(tok, "x1.")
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
	m.Write([]byte("familiar-webtoken-v1\x00"))
	m.Write([]byte(payload))
	return m.Sum(nil)
}
