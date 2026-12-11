// SPDX-License-Identifier: Apache-2.0

// Package denylist matches text against the site's denylist: the same terms
// and the same matching as scripts/check-private.sh (grep -i -w -F):
// case-insensitive, whole words, fixed strings. The terms come from a file
// mounted from a Secret, never from git. Callers fail closed when a list is
// configured but couldn't be read (Configured && !OK).
//
// drafts' public-doc gate (M6 milestone 2) uses it before Open PR; the web
// brokers (milestone 3) use it so no denylisted term leaves in a search query
// or a URL.
package denylist

import (
	"os"
	"sort"
	"strings"
)

// List is a loaded denylist.
type List struct {
	Configured bool     // a file was named
	OK         bool     // and it was read
	Terms      []string // lower-cased
}

// Hit is a term found, with the first line it's on (from 1).
type Hit struct {
	Term string
	Line int
}

// Load reads the terms from file, one per line; blank lines and lines
// starting with # are skipped. An empty file name means no list.
func Load(file string) List {
	if file == "" {
		return List{}
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return List{Configured: true}
	}
	d := List{Configured: true, OK: true}
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		d.Terms = append(d.Terms, strings.ToLower(l))
	}
	return d
}

func isWordByte(c byte) bool {
	return c == '_' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// Hits returns every term found as a whole word, with the first line it's
// on, sorted by line.
func (d List) Hits(content string) []Hit {
	var out []Hit
	lines := strings.Split(strings.ToLower(content), "\n")
	for _, term := range d.Terms {
	next:
		for i, l := range lines {
			for from := 0; ; {
				j := strings.Index(l[from:], term)
				if j < 0 {
					break
				}
				start, end := from+j, from+j+len(term)
				if (start == 0 || !isWordByte(l[start-1])) && (end == len(l) || !isWordByte(l[end])) {
					out = append(out, Hit{Term: term, Line: i + 1})
					break next
				}
				from = start + 1
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Line < out[j].Line })
	return out
}
