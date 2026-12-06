// SPDX-License-Identifier: Apache-2.0

package designtoken

import (
	"errors"
	"strings"
	"testing"
	"time"
)

var key = []byte(strings.Repeat("k", 32))

func good() Claims {
	return Claims{Draft: "stormkeep/almanac/v3", Upstream: "runlevel-six/stormkeep", Fork: "forks/stormkeep",
		Path: "docs/designs/almanac.md", Branch: "familiar/design-almanac", SHA256: Sum([]byte("# doc\n")), Exp: time.Now().Add(time.Minute).Unix()}
}

func TestRoundTrip(t *testing.T) {
	tok, err := Sign(key, good())
	if err != nil {
		t.Fatal(err)
	}
	c, err := Verify(key, tok, time.Now())
	if err != nil || c != good() {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestRefuses(t *testing.T) {
	for name, mod := range map[string]func(*Claims){
		"path outside designs": func(c *Claims) { c.Path = "README.md" },
		"nested path":          func(c *Claims) { c.Path = "docs/designs/a/b.md" },
		"traversal":            func(c *Claims) { c.Path = "docs/designs/../x.md" },
		"not markdown":         func(c *Claims) { c.Path = "docs/designs/x.go" },
		"branch mismatch":      func(c *Claims) { c.Branch = "familiar/design-other" },
		"build branch":         func(c *Claims) { c.Branch = "familiar/build-almanac" },
		"bad digest":           func(c *Claims) { c.SHA256 = "abc" },
		"bad fork":             func(c *Claims) { c.Fork = "../x" },
	} {
		c := good()
		mod(&c)
		if _, err := Sign(key, c); err == nil {
			t.Errorf("%s: signed", name)
		}
	}
	tok, _ := Sign(key, good())
	if _, err := Verify([]byte(strings.Repeat("x", 32)), tok, time.Now()); !errors.Is(err, ErrSignature) {
		t.Errorf("wrong key: %v", err)
	}
	if _, err := Verify(key, tok, time.Now().Add(time.Hour)); !errors.Is(err, ErrExpired) {
		t.Errorf("expiry: %v", err)
	}
	if _, err := Verify(key, "v1."+strings.TrimPrefix(tok, "d1."), time.Now()); !errors.Is(err, ErrMalformed) {
		t.Errorf("build-token prefix accepted: %v", err)
	}
	if Slug("docs/designs/almanac.md") != "almanac" || Slug("docs/designs/Almanac.md") != "" {
		t.Error("Slug")
	}
}
