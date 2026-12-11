// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/runlevel-six/familiar/tools/internal/mcp"
	"github.com/runlevel-six/familiar/tools/internal/worktoken"
)

// What each profile may read and write, inside its own item's directory
// (items/<item>/). Paths the model gives are relative to that directory; the
// broker adds the prefix, so no path can reach another item, the template or
// the repository's README. Gitea's grants (team broker: code and pulls on the
// registered work repos only) and main's protection are the guardrail; this
// table is what makes a plan session a plan session (D57).
type profile struct {
	readFiles   []string // files in the item directory (a few one level down, e.g. eval/checks.yaml)
	readDirs    []string // directories whose files (one level) may be read
	writeFiles  []string // files write_file may replace or create
	writeDirs   []string // directories where write_file may write .md files (one level)
	handoff     string   // where write_handoff writes: this prefix + <own session>.md; empty: never
	siteProfile bool     // may read the site profile (read_site_profile)
}

var profiles = map[string]profile{
	worktoken.ProfilePlan: {
		readFiles:  []string{"item.md", "brief.md", "decisions.md"},
		readDirs:   []string{"handoffs", "promoted"},
		writeFiles: []string{"item.md", "brief.md", "decisions.md"},
		handoff:    "handoffs/",
	},
	// design (milestone 2): the public design doc and the private deploy note
	// in design/, the item's decisions, and the acceptance checks it drafts for
	// the owner to approve at its gate (D64). The public doc reaches the code
	// repo only through drafts' Open PR, by the owner.
	worktoken.ProfileDesign: {
		readFiles:   []string{"item.md", "brief.md", "decisions.md", "eval/checks.yaml"},
		readDirs:    []string{"handoffs", "promoted", "design"},
		writeFiles:  []string{"item.md", "decisions.md", "eval/checks.yaml"},
		writeDirs:   []string{"design"},
		handoff:     "handoffs/",
		siteProfile: true,
	},
	// research (milestone 3): the shareable question (brief.md) and its own
	// directory, nothing else of the item: no item.md, decisions, handoffs,
	// promoted excerpts or site profile, since what it reads may leave in a
	// search query. Its handoff stays in research/ too: plan and design read
	// handoffs/ as trusted, and research text is untrusted until Jase
	// promotes an excerpt of it. Plan and design never read research/.
	worktoken.ProfileResearch: {
		readFiles: []string{"brief.md"},
		readDirs:  []string{"research"},
		writeDirs: []string{"research"},
		handoff:   "research/handoff-",
	},
}

const maxFileBytes = 64 << 10

var segmentRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

// cleanRel checks that p is a clean relative path of valid segments.
func cleanRel(p string) ([]string, error) {
	if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, `\`) || path.Clean(p) != p {
		return nil, mcp.Errorf("path %q must be a clean relative path inside your item, such as item.md", p)
	}
	parts := strings.Split(p, "/")
	for _, s := range parts {
		if !segmentRe.MatchString(s) {
			return nil, mcp.Errorf("path %q has an invalid segment %q", p, s)
		}
	}
	return parts, nil
}

func (pr profile) canRead(p string) error {
	parts, err := cleanRel(p)
	if err != nil {
		return err
	}
	switch {
	case slices.Contains(pr.readFiles, p):
		return nil
	case len(parts) == 2 && slices.Contains(pr.readDirs, parts[0]):
		return nil
	}
	return mcp.OutOfScopef("path %q is outside what this session may read (%s, and files in %s/)",
		p, strings.Join(pr.readFiles, ", "), strings.Join(pr.readDirs, "/, "))
}

func (pr profile) canWrite(p string) error {
	parts, err := cleanRel(p)
	if err != nil {
		return err
	}
	if pr.handoff != "" && strings.HasPrefix(p, pr.handoff) {
		return mcp.Errorf("path %q: write your handoff with write_handoff", p)
	}
	if slices.Contains(pr.writeFiles, p) {
		return nil
	}
	if len(parts) == 2 && slices.Contains(pr.writeDirs, parts[0]) && path.Ext(parts[1]) == ".md" {
		return nil
	}
	where := strings.Join(pr.writeFiles, ", ")
	for _, d := range pr.writeDirs {
		where += ", " + d + "/*.md"
	}
	return mcp.OutOfScopef("path %q is outside what this session may write (%s)", p, where)
}

// lists reports whether a directory of the item holds anything this
// profile may read (for list_files).
func (pr profile) lists(dir string) bool {
	if slices.Contains(pr.readDirs, dir) {
		return true
	}
	for _, f := range pr.readFiles {
		if strings.HasPrefix(f, dir+"/") {
			return true
		}
	}
	return false
}

// checkContent: text only, within the size cap. Deleting isn't possible.
func checkContent(p string, content []byte) error {
	switch {
	case len(bytes.TrimSpace(content)) == 0:
		return mcp.Errorf("%s: empty content; files can't be deleted through you", p)
	case len(content) > maxFileBytes:
		return mcp.Errorf("%s: %d bytes is over the %d-byte limit", p, len(content), maxFileBytes)
	case !utf8.Valid(content) || bytes.IndexByte(content, 0) >= 0:
		return mcp.Errorf("%s: content must be UTF-8 text", p)
	}
	return nil
}

// oneLine makes a commit or PR title: one line, at most 100 characters.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(strings.ToValidUTF8(s, "?")), " ")
	if len(s) > 100 {
		s = strings.ToValidUTF8(s[:100], "")
	}
	return s
}

// plain makes model text safe inside a fenced block in a PR body: no fence
// can be closed early, so nothing in it renders (links, images, HTML).
func plain(s string, maxLen int) string {
	s = strings.ToValidUTF8(s, "?")
	s = strings.ReplaceAll(s, "```", "'''")
	s = strings.ReplaceAll(s, "~~~", "---")
	if len(s) > maxLen {
		s = strings.ToValidUTF8(s[:maxLen], "") + "\n[truncated]"
	}
	return s
}

func trailers(c worktoken.Claims, auditID string) string {
	return fmt.Sprintf("\n\nFamiliar-Session: %s\nFamiliar-Profile: %s\nFamiliar-Audit-Id: %s", c.Session, c.Profile, auditID)
}
