// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"strings"
)

// denylist is the site's denylist, matched as tools/internal/denylist and
// scripts/check-private.sh do (grep -i -w -F): case-insensitive, whole
// words, fixed strings. This module can't import that package; a test pins
// the same cases. sanctum checks a research question with it before the
// question becomes brief.md, since research searches with it.
type denylist struct {
	configured bool // a file was named
	ok         bool // and read: a configured list that wasn't refuses everything
	terms      []string
}

func loadDenylist(file string) denylist {
	if file == "" {
		return denylist{}
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return denylist{configured: true}
	}
	d := denylist{configured: true, ok: true}
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			d.terms = append(d.terms, strings.ToLower(l))
		}
	}
	return d
}

func isWordByte(c byte) bool {
	return c == '_' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// hits returns the terms found in text as whole words.
func (d denylist) hits(text string) []string {
	var out []string
	low := strings.ToLower(text)
	for _, term := range d.terms {
		for from := 0; ; {
			j := strings.Index(low[from:], term)
			if j < 0 {
				break
			}
			start, end := from+j, from+j+len(term)
			if (start == 0 || !isWordByte(low[start-1])) && (end == len(low) || !isWordByte(low[end])) {
				out = append(out, term)
				break
			}
			from = start + 1
		}
	}
	return out
}
