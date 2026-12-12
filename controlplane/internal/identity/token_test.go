// SPDX-License-Identifier: Apache-2.0

package identity

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

func claims() Claims {
	return Claims{Fence: 7, Assignment: "a1", Project: "p1", Template: "reasoning", Audience: AudControl, Expires: now.Add(time.Hour).Unix()}
}

func TestTokens(t *testing.T) {
	s, err := NewSigner([]byte(strings.Repeat("k", 32)))
	if err != nil {
		t.Fatal(err)
	}
	other, _ := NewSigner([]byte(strings.Repeat("o", 32)))
	tok, err := s.Sign(claims(), now)
	if err != nil {
		t.Fatal(err)
	}
	if c, err := s.Verify(tok, AudControl, now); err != nil || c.Fence != 7 || c.Assignment != "a1" {
		t.Fatalf("%+v %v", c, err)
	}
	// Tamper with the claims (fence 7 → 8) keeping the signature.
	p, sig, _ := strings.Cut(strings.TrimPrefix(tok, prefix), ".")
	raw, _ := base64.RawURLEncoding.DecodeString(p)
	forged := prefix + base64.RawURLEncoding.EncodeToString([]byte(strings.Replace(string(raw), `"fence":7`, `"fence":8`, 1))) + "." + sig
	other2, _ := other.Sign(claims(), now)
	for name, c := range map[string]struct {
		tok, aud string
		at       time.Time
		want     error
	}{
		"forged claims":  {forged, AudControl, now, ErrSignature},
		"other key":      {other2, AudControl, now, ErrSignature},
		"other audience": {tok, AudModelGate, now, ErrAudience},
		"expired":        {tok, AudControl, now.Add(2 * time.Hour), ErrExpired},
		"no prefix":      {strings.TrimPrefix(tok, prefix), AudControl, now, ErrMalformed},
		"empty":          {"", AudControl, now, ErrMalformed},
		"garbage":        {"e1.!!!.???", AudControl, now, ErrMalformed},
		"extra segment":  {tok + ".x", AudControl, now, ErrMalformed},
	} {
		if _, err := s.Verify(c.tok, c.aud, c.at); !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", name, err, c.want)
		}
	}
	long := claims()
	long.Expires = now.Add(13 * time.Hour).Unix()
	if _, err := s.Sign(long, now); err == nil {
		t.Fatal("signed a token longer than MaxLifetime")
	}
	inc := claims()
	inc.Project = ""
	if _, err := s.Sign(inc, now); err == nil {
		t.Fatal("signed incomplete claims")
	}
	if _, err := NewSigner([]byte("short")); err == nil {
		t.Fatal("short key accepted")
	}
}
