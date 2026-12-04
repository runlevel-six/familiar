// SPDX-License-Identifier: Apache-2.0

package buildtoken

import (
	"errors"
	"strings"
	"testing"
	"time"
)

var key = []byte("0123456789abcdef0123456789abcdef")

func claims() Claims {
	return Claims{Build: "stormkeep-12-1", Forge: "github", Upstream: "runlevel-six/stormkeep",
		Push: "runlevel-six-builds/stormkeep", Branch: "familiar/build-12-1", Step: StepBuild,
		Exp: time.Date(2026, 12, 4, 20, 0, 0, 0, time.UTC).Unix()}
}

func TestRoundTrip(t *testing.T) {
	tok, err := Sign(key, claims())
	if err != nil {
		t.Fatal(err)
	}
	got, err := Verify(key, tok, time.Date(2026, 12, 4, 19, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if got != claims() {
		t.Errorf("claims %+v", got)
	}
}

func TestRejects(t *testing.T) {
	now := time.Date(2026, 12, 4, 19, 0, 0, 0, time.UTC)
	tok, _ := Sign(key, claims())
	p, s, _ := strings.Cut(strings.TrimPrefix(tok, "v1."), ".")
	other, _ := Sign(key, func() Claims { c := claims(); c.Step = StepVerify; return c }())
	op, _, _ := strings.Cut(strings.TrimPrefix(other, "v1."), ".")
	for name, tt := range map[string]struct {
		tok  string
		now  time.Time
		key  []byte
		want error
	}{
		"expired":             {tok, time.Date(2026, 12, 4, 20, 0, 0, 0, time.UTC), key, ErrExpired},
		"other key":           {tok, now, []byte("another key that is 32 bytes lon"), ErrSignature},
		"swapped payload":     {"v1." + op + "." + s, now, key, ErrSignature},
		"no version":          {p + "." + s, now, key, ErrMalformed},
		"no signature":        {"v1." + p, now, key, ErrMalformed},
		"empty":               {"", now, key, ErrMalformed},
		"truncated signature": {"v1." + p + "." + s[:10], now, key, ErrSignature},
	} {
		if _, err := Verify(tt.key, tt.tok, tt.now); !errors.Is(err, tt.want) {
			t.Errorf("%s: %v, want %v", name, err, tt.want)
		}
	}
	if _, err := Verify([]byte("short"), tok, now); err == nil {
		t.Error("short key accepted")
	}
}

func TestValidate(t *testing.T) {
	for name, mut := range map[string]func(*Claims){
		"branch outside prefix": func(c *Claims) { c.Branch = "main" },
		"branch with slash":     func(c *Claims) { c.Branch = "familiar/build-1/x" },
		"repo traversal":        func(c *Claims) { c.Push = "a/../b" },
		"repo with ..":          func(c *Claims) { c.Upstream = "a/b..c" },
		"no owner":              func(c *Claims) { c.Upstream = "stormkeep" },
		"step":                  func(c *Claims) { c.Step = "deploy" },
		"forge":                 func(c *Claims) { c.Forge = "gitlab" },
		"build id":              func(c *Claims) { c.Build = "Bad ID" },
		"no exp":                func(c *Claims) { c.Exp = 0 },
		"bad base":              func(c *Claims) { c.Base = "main" },
	} {
		c := claims()
		mut(&c)
		if _, err := Sign(key, c); err == nil {
			t.Errorf("%s: signed", name)
		}
	}
}
