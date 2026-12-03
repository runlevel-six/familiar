// SPDX-License-Identifier: Apache-2.0

package advisory

import (
	"regexp"
	"strconv"
	"strings"
)

// Version comparison, for telling whether a running image is already at or
// past an advisory's fix. Deliberately simple: numeric dotted versions, a
// leading "v", and pre-release suffixes (rc, alpha, beta, pre, dev) that sort
// before the release. Any other suffix ("-alpine", "-20261009") names a build
// variant and is ignored. Anything else doesn't parse, and a version that
// doesn't parse is never called patched.

type version struct {
	nums []int // at least two: major, minor
	pre  bool
	preN int
	preS string
}

var (
	versionCoreRe = regexp.MustCompile(`^v?([0-9]{1,6}(?:\.[0-9]{1,6}){1,3})(.*)$`)
	preRe         = regexp.MustCompile(`^[-.~]?(alpha|beta|pre|rc|dev)\.?([0-9]{0,6})$`)
)

func parseVersion(s string) (version, bool) {
	m := versionCoreRe.FindStringSubmatch(strings.ToLower(strings.TrimSpace(s)))
	if m == nil {
		return version{}, false
	}
	var v version
	for _, p := range strings.Split(m[1], ".") {
		n, err := strconv.Atoi(p)
		if err != nil {
			return version{}, false
		}
		v.nums = append(v.nums, n)
	}
	if pm := preRe.FindStringSubmatch(m[2]); pm != nil {
		v.pre, v.preS = true, pm[1]
		v.preN, _ = strconv.Atoi(pm[2])
	}
	return v, true
}

func (v version) num(i int) int {
	if i < len(v.nums) {
		return v.nums[i]
	}
	return 0
}

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func compare(a, b version) int {
	for i := 0; i < max(len(a.nums), len(b.nums)); i++ {
		if c := cmpInt(a.num(i), b.num(i)); c != 0 {
			return c
		}
	}
	switch {
	case a.pre && !b.pre:
		return -1
	case !a.pre && b.pre:
		return 1
	case a.pre && b.pre:
		if c := strings.Compare(a.preS, b.preS); c != 0 {
			return c
		}
		return cmpInt(a.preN, b.preN)
	}
	return 0
}

// series compares the release lines (major.minor) of two versions.
func series(a, b version) int {
	if c := cmpInt(a.num(0), b.num(0)); c != 0 {
		return c
	}
	return cmpInt(a.num(1), b.num(1))
}

// inRange reports whether v is within one affected-versions entry as
// versionRange normalises it ("1.2.3", "<1.2.3", ">=1.2", "1.0 - 1.4").
// ok is false when the entry doesn't parse.
func inRange(v version, entry string) (in, ok bool) {
	if lo, hi, cut := strings.Cut(entry, " - "); cut {
		l, ok1 := parseVersion(lo)
		h, ok2 := parseVersion(hi)
		if !ok1 || !ok2 {
			return false, false
		}
		return compare(v, l) >= 0 && compare(v, h) <= 0, true
	}
	op := ""
	for _, o := range []string{"<=", ">=", "<", ">", "="} {
		if strings.HasPrefix(entry, o) {
			op, entry = o, strings.TrimSpace(entry[len(o):])
			break
		}
	}
	e, ok := parseVersion(entry)
	if !ok {
		return false, false
	}
	c := compare(v, e)
	switch op {
	case "<":
		return c < 0, true
	case "<=":
		return c <= 0, true
	case ">":
		return c > 0, true
	case ">=":
		return c >= 0, true
	}
	return c == 0, true
}

// Fix statuses, for one running version against one product in a record.
const (
	// Shown by default: the running version may be affected.
	StatusBelowFix = "below_fix"           // same release line, older than the fix
	StatusAffected = "in_affected_range"   // no fix given, but inside a stated affected range
	StatusNewerFix = "fix_in_newer_series" // the only fix named is on a newer release line
	StatusUnknown  = "unknown"             // no usable version on one side
	// Hidden by default.
	StatusPatched     = "patched"              // same release line, at or past the fix
	StatusNotAffected = "not_affected"         // outside every stated affected range
	StatusOlderSeries = "fix_for_older_series" // the fix is for an older release line than the one running
)

// FixStatus compares a running version (an image tag) with one product of a
// record.
func FixStatus(running string, p Product) string {
	rv, ok := parseVersion(running)
	if !ok {
		return StatusUnknown
	}
	fv, fok := parseVersion(p.FixedVersion)
	if fok && series(rv, fv) == 0 {
		if compare(rv, fv) >= 0 {
			return StatusPatched
		}
		return StatusBelowFix
	}
	// Stated ranges, when every entry parses.
	if len(p.AffectedVersions) > 0 {
		all, any := true, false
		for _, e := range p.AffectedVersions {
			in, ok := inRange(rv, e)
			all = all && ok
			any = any || in
		}
		if all {
			if !any {
				return StatusNotAffected
			}
			if !fok {
				return StatusAffected
			}
		}
	}
	if fok {
		if series(rv, fv) > 0 {
			return StatusOlderSeries
		}
		return StatusNewerFix
	}
	return StatusUnknown
}

// Hidden reports whether a status means the running version needs nothing
// from this advisory.
func Hidden(status string) bool {
	return status == StatusPatched || status == StatusNotAffected || status == StatusOlderSeries
}
