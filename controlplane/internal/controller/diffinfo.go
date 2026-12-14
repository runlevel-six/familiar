// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"encoding/json"
	"strings"
)

// DiffInfoSchema is migration 20 (red-team F-1): the description of a pull
// request's whole diff, kept beside the part of its text that is stored, so
// the owner sees when a diff was cut and every file it changes.
const DiffInfoSchema = `
ALTER TABLE deployments ADD COLUMN diff_info TEXT NOT NULL DEFAULT '';
ALTER TABLE builds ADD COLUMN pr_diff_info TEXT NOT NULL DEFAULT '';
`

// MaxDeployDiff caps the diff text a deployment keeps.
const MaxDeployDiff = 64 << 10

// MaxDiffFiles caps the files a DiffInfo lists.
const MaxDiffFiles = 2000

// DiffFile is one changed file and its added and removed lines.
type DiffFile struct {
	Name string `json:"name"`
	Add  int    `json:"add"`
	Del  int    `json:"del"`
}

// DiffInfo describes a whole diff. The forge broker reports it; when it does
// not, KeepDiff derives it from the text it has.
type DiffInfo struct {
	Bytes         int64      `json:"bytes"`          // the whole diff's size
	SHA256        string     `json:"sha256"`         // of the whole diff, when the broker read all of it
	Truncated     bool       `json:"truncated"`      // the stored text is only the start
	Files         []DiffFile `json:"files"`          // every changed file, up to MaxDiffFiles
	FilesComplete bool       `json:"files_complete"` // Files names every changed file
}

// ParseDiffInfo reads a stored description ("" gives the zero value).
func ParseDiffInfo(s string) DiffInfo {
	var d DiffInfo
	_ = json.Unmarshal([]byte(s), &d)
	return d
}

// DiffFiles counts the files and lines of a unified diff's text.
func DiffFiles(diff string) []DiffFile {
	var out []DiffFile
	for _, line := range strings.Split(diff, "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			name := line[len("diff --git "):]
			if i := strings.LastIndex(name, " b/"); i >= 0 {
				name = name[i+3:]
			}
			out = append(out, DiffFile{Name: name})
		case len(out) == 0:
		case strings.HasPrefix(line, "+++ ") || strings.HasPrefix(line, "--- "):
		case strings.HasPrefix(line, "+"):
			out[len(out)-1].Add++
		case strings.HasPrefix(line, "-"):
			out[len(out)-1].Del++
		}
	}
	return out
}

// KeepDiff cuts a diff's text to max bytes at a line and returns the
// description to store with it. info is the broker's description (JSON, or
// ""). Without one, a text at or over the cap is taken as cut (the broker
// may have cut it) and its files as possibly incomplete.
func KeepDiff(diff, info string, max int) (string, string) {
	d := ParseDiffInfo(info)
	if info == "" {
		d = DiffInfo{Bytes: int64(len(diff)), Truncated: len(diff) >= max, FilesComplete: len(diff) < max}
		d.Files = DiffFiles(diff)
	}
	if len(diff) > max {
		cut := strings.LastIndexByte(diff[:max], '\n')
		if cut <= 0 {
			cut = max
		}
		diff = diff[:cut+1]
		d.Truncated = true
	}
	if len(d.Files) > MaxDiffFiles {
		d.Files, d.FilesComplete = d.Files[:MaxDiffFiles], false
	}
	if d.Files == nil {
		d.Files = []DiffFile{}
	}
	b, _ := json.Marshal(d)
	return diff, string(b)
}
