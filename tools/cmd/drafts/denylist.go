// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"sort"
	"strings"
)

// The public-doc gate (M6 milestone 2): before Open PR publishes a design,
// it is checked against the site's denylist, the same terms and the same
// matching as scripts/check-private.sh (grep -i -w -F): case-insensitive,
// whole words, fixed strings. The terms come from a file mounted from a
// Secret, never from git. If a file is configured but can't be read, Open PR
// is refused: the gate fails closed.
type denylist struct {
	configured bool
	ok         bool
	terms      []string // lower-cased
}

type denyHit struct {
	Term string
	Line int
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
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		d.terms = append(d.terms, strings.ToLower(l))
	}
	return d
}

func isWordByte(c byte) bool {
	return c == '_' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// hits returns every term found as a whole word, with the first line it's
// on, sorted by line.
func (d denylist) hits(content string) []denyHit {
	var out []denyHit
	lines := strings.Split(strings.ToLower(content), "\n")
	for _, term := range d.terms {
	next:
		for i, l := range lines {
			for from := 0; ; {
				j := strings.Index(l[from:], term)
				if j < 0 {
					break
				}
				start, end := from+j, from+j+len(term)
				if (start == 0 || !isWordByte(l[start-1])) && (end == len(l) || !isWordByte(l[end])) {
					out = append(out, denyHit{Term: term, Line: i + 1})
					break next
				}
				from = start + 1
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Line < out[j].Line })
	return out
}
