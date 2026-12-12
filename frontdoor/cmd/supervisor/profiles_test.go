// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The profiles shipped in the image (frontdoor/profiles): each one's
// mcp.json loads, every tool it names has a rule in permission.yaml (asked
// or allowed), every rule names a tool of its servers (or one that must
// stay refused), and a server's token is the one it is meant to take.
func TestShippedProfiles(t *testing.T) {
	dirs, err := filepath.Glob("../../profiles/*")
	if err == nil && len(dirs) == 0 {
		t.Skip("profiles/ not present (the image build's test stage copies cmd/ only)")
	}
	if err != nil || len(dirs) < 3 {
		t.Fatalf("profiles: %v %v", dirs, err)
	}
	for _, dir := range dirs {
		name := filepath.Base(dir)
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			continue // e.g. a Finder .DS_Store on the laptop
		}
		servers, err := loadServers(filepath.Join(dir, "mcp.json"), "http://broker:8080/mcp")
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, "permission.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		rules := map[string][]string{}
		section := ""
		for _, l := range strings.Split(string(b), "\n") {
			l, _, _ = strings.Cut(l, "#")
			switch t := strings.TrimSpace(l); {
			case strings.HasSuffix(t, ":") && t != "user:":
				section = strings.TrimSuffix(t, ":")
			case strings.HasPrefix(t, "- "):
				rules[section] = append(rules[section], strings.TrimSpace(t[2:]))
			}
		}
		tools := map[string]bool{}
		for _, sv := range servers {
			for _, tl := range sv.Tools {
				tools[sv.Name+"__"+tl] = true
			}
			web := strings.Contains(sv.URL, "web-search.") || strings.Contains(sv.URL, "web-read.")
			if sv.WorkToken != (sv.URL == "http://broker:8080/mcp") || sv.WebToken != web {
				t.Errorf("%s: server %s takes the wrong token", name, sv.Name)
			}
		}
		for tl := range tools {
			if !slices.Contains(rules["always_allow"], tl) && !slices.Contains(rules["ask_before"], tl) {
				t.Errorf("%s: %s has no rule", name, tl)
			}
		}
		for _, sec := range []string{"always_allow", "ask_before"} {
			for _, r := range rules[sec] {
				if !tools[r] {
					t.Errorf("%s: %s rule for %s, not one of its servers' tools", name, sec, r)
				}
			}
		}
		for _, r := range rules["never_allow"] {
			if tools[r] {
				t.Errorf("%s: %s is both a required tool and never allowed", name, r)
			}
		}
		for _, w := range []string{"work__write_file", "work__write_handoff", "work__open_gate"} {
			if tools[w] && !slices.Contains(rules["ask_before"], w) {
				t.Errorf("%s: %s must ask", name, w)
			}
		}
	}
}
