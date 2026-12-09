// SPDX-License-Identifier: Apache-2.0

package worktoken

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/buildtoken"
)

var key = []byte(strings.Repeat("k", 32))

func good() Claims {
	return Claims{Session: "s20261209-a1b2", Project: "stormkeep-upkeep", Item: "2026-12-09-first-item",
		Profile: ProfilePlan, Exp: time.Now().Add(12 * time.Hour).Unix()}
}

func TestRoundTrip(t *testing.T) {
	tok, err := Sign(key, good())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(tok, "w1.") {
		t.Fatalf("prefix: %s", tok)
	}
	c, err := Verify(key, tok, time.Now())
	if err != nil || c != good() {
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
	if _, err := Verify(key, "w1."+p[1]+"x."+p[2], now); err == nil {
		t.Error("tampered payload accepted")
	}
	for _, bad := range []string{"", "w1.", "w1.abc", "v1." + p[1] + "." + p[2], tok + ".extra"} {
		if _, err := Verify(key, bad, now); !errors.Is(err, ErrMalformed) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// A build token signed with the same key is not a work token.
func TestBuildTokenRefused(t *testing.T) {
	bt, err := buildtoken.Sign(key, buildtoken.Claims{Build: "x-1", Forge: "gitea", Upstream: "work/stormkeep-upkeep",
		Push: "work/stormkeep-upkeep", Branch: "familiar/build-x", Step: buildtoken.StepBuild, Exp: time.Now().Add(time.Hour).Unix()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(key, bt, time.Now()); err == nil {
		t.Fatal("build token accepted")
	}
	if _, err := Verify(key, "w1."+strings.TrimPrefix(bt, "v1."), time.Now()); !errors.Is(err, ErrSignature) {
		t.Fatalf("build token with w1 prefix: %v", err)
	}
}
