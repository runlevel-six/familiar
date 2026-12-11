// SPDX-License-Identifier: Apache-2.0

package webtoken

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/worktoken"
)

var key = []byte(strings.Repeat("k", 32))

func good() Claims {
	return Claims{Session: "s20261209-a1b2", Project: "stormkeep-upkeep", Item: "2026-12-09-first-item",
		Profile: ProfileResearch, Exp: time.Now().Add(12 * time.Hour).Unix()}
}

func TestRoundTrip(t *testing.T) {
	g := good()
	tok, err := Sign(key, g)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(tok, "x1.") {
		t.Fatalf("prefix: %s", tok)
	}
	c, err := Verify(key, tok, time.Now())
	if err != nil || c != g {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestSignRefuses(t *testing.T) {
	for name, mod := range map[string]func(*Claims){
		"short session":     func(c *Claims) { c.Session = "abc" },
		"session slash":     func(c *Claims) { c.Session = "s2026/../main" },
		"project traversal": func(c *Claims) { c.Project = "../platform" },
		"project with org":  func(c *Claims) { c.Project = "apps/x" },
		"template repo":     func(c *Claims) { c.Project = "_template" },
		"item no date":      func(c *Claims) { c.Item = "first-item" },
		"item bad date":     func(c *Claims) { c.Item = "2026-13-40-x" },
		"item traversal":    func(c *Claims) { c.Item = "2026-12-09-../x" },
		"item nested":       func(c *Claims) { c.Item = "2026-12-09-a/b" },
		"unknown profile":   func(c *Claims) { c.Profile = "deploy" },
		"plan profile":      func(c *Claims) { c.Profile = "plan" },
		"no expiry":         func(c *Claims) { c.Exp = 0 },
	} {
		c := good()
		mod(&c)
		if _, err := Sign(key, c); err == nil {
			t.Errorf("%s: signed", name)
		}
	}
	if _, err := Sign([]byte("short"), good()); err == nil {
		t.Error("short key accepted")
	}
}

func TestVerifyRefuses(t *testing.T) {
	tok, _ := Sign(key, good())
	now := time.Now()
	if _, err := Verify([]byte(strings.Repeat("x", 32)), tok, now); !errors.Is(err, ErrSignature) {
		t.Errorf("wrong key: %v", err)
	}
	if _, err := Verify(key, tok, now.Add(13*time.Hour)); !errors.Is(err, ErrExpired) {
		t.Errorf("expiry: %v", err)
	}
	long := good()
	long.Exp = now.Add(MaxLifetime + time.Hour).Unix()
	ltok, _ := Sign(key, long)
	if _, err := Verify(key, ltok, now); !errors.Is(err, ErrTooLong) {
		t.Errorf("lifetime cap: %v", err)
	}
	// The payload tampered with but the signature kept.
	p := strings.Split(tok, ".")
	if _, err := Verify(key, "x1."+p[1]+"x."+p[2], now); err == nil {
		t.Error("tampered payload accepted")
	}
	for _, bad := range []string{"", "x1.", "x1.abc", "w1." + p[1] + "." + p[2], tok + ".extra"} {
		if _, err := Verify(key, bad, now); !errors.Is(err, ErrMalformed) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// A work token signed with the same key is not a web token, with its own
// prefix or with this one.
func TestWorkTokenRefused(t *testing.T) {
	wt, err := worktoken.Sign(key, worktoken.Claims{Session: "s20261209-a1b2", Project: "stormkeep-upkeep",
		Item: "2026-12-09-first-item", Profile: worktoken.ProfileDesign, Exp: time.Now().Add(time.Hour).Unix()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(key, wt, time.Now()); err == nil {
		t.Fatal("work token accepted")
	}
	if _, err := Verify(key, "x1."+strings.TrimPrefix(wt, "w1."), time.Now()); !errors.Is(err, ErrSignature) {
		t.Fatalf("work token with x1 prefix: %v", err)
	}
	// And the other way round: a web token is no work token.
	xt, _ := Sign(key, good())
	if _, err := worktoken.Verify(key, "w1."+strings.TrimPrefix(xt, "x1."), time.Now()); !errors.Is(err, worktoken.ErrSignature) {
		t.Fatalf("web token as a work token: %v", err)
	}
}
