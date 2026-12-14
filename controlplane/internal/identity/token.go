// SPDX-License-Identifier: Apache-2.0

// Package identity issues and verifies execution tokens: the only identity
// a worker has (S-02). A token names one execution (its fence), the
// assignment and project, the audience it is for, and an expiry; it is
// HMAC-signed with a key only the control plane holds. Possession is not
// enough: the control plane also requires the fence to be live, so
// cancelling, suspending or losing the lease revokes the token at once.
package identity

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	prefix      = "e1."
	domain      = "familiar-execution-token-v1\x00"
	MaxLifetime = 12 * time.Hour
)

// Audiences: a token for one service is refused by the others.
const (
	AudControl = "control" // the control plane's worker API
	// AudBroker: the token a worker hands to brokers (model-gate included),
	// which forward it to the broker decision API. It is no worker-API
	// credential, so a broker can't act as the worker.
	AudBroker = "broker"
	// AudVerify: a verifier pod's fetch-only credential for one build's
	// candidate (M3, ADR-0014). It names no execution (Fence 0): the
	// verifier is no worker, and the candidate commit rides in Template.
	AudVerify = "verify"
)

var (
	ErrMalformed = errors.New("malformed token")
	ErrSignature = errors.New("bad token signature")
	ErrExpired   = errors.New("token expired")
	ErrAudience  = errors.New("token not for this service")
)

type Claims struct {
	Fence      int64  `json:"fence"`
	Assignment string `json:"assignment"`
	Project    string `json:"project"`
	Template   string `json:"template"`
	Audience   string `json:"aud"`
	Expires    int64  `json:"exp"`   // unix seconds
	Epoch      int64  `json:"epoch"` // the database's fencing epoch at issue (ADR-0004 restore safety)
}

type Signer struct{ key []byte }

func NewSigner(key []byte) (*Signer, error) {
	if len(key) < 32 {
		return nil, errors.New("execution token key must be at least 32 bytes")
	}
	return &Signer{key: bytes.Clone(key)}, nil
}

func (s *Signer) mac(payload []byte) []byte {
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte(domain))
	m.Write(payload)
	return m.Sum(nil)
}

// Sign issues a token. Lifetimes over MaxLifetime are refused.
func (s *Signer) Sign(c Claims, now time.Time) (string, error) {
	if (c.Fence <= 0) != (c.Audience == AudVerify) || c.Fence < 0 || c.Assignment == "" || c.Project == "" || c.Audience == "" {
		return "", fmt.Errorf("%w: incomplete claims", ErrMalformed)
	}
	if c.Expires <= now.Unix() || time.Unix(c.Expires, 0).Sub(now) > MaxLifetime {
		return "", fmt.Errorf("%w: lifetime must be within %v", ErrMalformed, MaxLifetime)
	}
	payload, _ := json.Marshal(c)
	enc := base64.RawURLEncoding
	return prefix + enc.EncodeToString(payload) + "." + enc.EncodeToString(s.mac(payload)), nil
}

// Verify checks format, signature, audience and expiry. Liveness of the
// fence is the caller's next check.
func (s *Signer) Verify(tok, audience string, now time.Time) (Claims, error) {
	var c Claims
	rest, ok := strings.CutPrefix(tok, prefix)
	if !ok {
		return c, ErrMalformed
	}
	p, sig, ok := strings.Cut(rest, ".")
	if !ok || strings.Contains(sig, ".") {
		return c, ErrMalformed
	}
	// Strict: only the canonical encoding verifies, so a token has exactly
	// one spelling (lenient decoding ignores the last character's unused
	// bits; found by red-team RT-01's tampering test, 2026-12-14).
	enc := base64.RawURLEncoding.Strict()
	payload, err1 := enc.DecodeString(p)
	mac, err2 := enc.DecodeString(sig)
	if err1 != nil || err2 != nil {
		return c, ErrMalformed
	}
	if !hmac.Equal(mac, s.mac(payload)) {
		return c, ErrSignature
	}
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return c, ErrMalformed
	}
	switch {
	case c.Audience != audience:
		return Claims{}, ErrAudience
	case now.Unix() >= c.Expires:
		return Claims{}, ErrExpired
	case time.Unix(c.Expires, 0).Sub(now) > MaxLifetime:
		return Claims{}, fmt.Errorf("%w: lifetime over %v", ErrMalformed, MaxLifetime)
	}
	return c, nil
}
