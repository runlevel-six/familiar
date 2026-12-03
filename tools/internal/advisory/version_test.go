// SPDX-License-Identifier: Apache-2.0

package advisory

import "testing"

func TestFixStatus(t *testing.T) {
	p := func(fixed string, affected ...string) Product {
		if affected == nil {
			affected = []string{}
		}
		return Product{Name: "x", AffectedVersions: affected, FixedVersion: fixed}
	}
	cases := []struct {
		running string
		p       Product
		want    string
	}{
		// The first live run (2026-12-03): traefik v3.7.18, rook v1.21.3.
		{"v3.7.18", p("3.7.18"), StatusPatched},
		{"v3.7.18", p("3.7.20"), StatusBelowFix},
		{"v3.7.18", p("v2.11.64"), StatusOlderSeries},
		{"v3.7.18", p("2.11.62", "<2.11.62"), StatusNotAffected},
		{"v3.7.18", p("3.8.0"), StatusNewerFix},
		{"v3.7.18", p("3.8.0-rc.2"), StatusNewerFix},
		{"v1.21.3", p("1.21.2"), StatusPatched},
		{"v1.21.3", p("1.20.10"), StatusOlderSeries},
		// Pre-releases sort before the release.
		{"3.8.0-rc.1", p("3.8.0-rc.2"), StatusBelowFix},
		{"3.8.0-rc.2", p("3.8.0"), StatusBelowFix},
		{"3.8.0", p("3.8.0-rc.2"), StatusPatched},
		// Variant suffixes are ignored; missing parts are zero.
		{"16.4-alpine", p("16.4"), StatusPatched},
		{"19.2", p("19.2.1"), StatusBelowFix},
		// Ranges, with no fix given.
		{"19.2.5", p("", "19.2.0 - 19.2.7"), StatusAffected},
		{"19.2.8", p("", "19.2.0 - 19.2.7"), StatusNotAffected},
		{"1.4.2", p("", "<=1.4.2", ">=2.0"), StatusAffected},
		// Nothing usable: never patched.
		{"latest", p("1.0"), StatusUnknown},
		{"16", p("16.17"), StatusUnknown},
		{"1.0.0", p(""), StatusUnknown},
		{"1.0.0", p("", "weird"), StatusUnknown},
	}
	for _, c := range cases {
		if got := FixStatus(c.running, c.p); got != c.want {
			t.Errorf("running %s, fixed %q affected %v: got %s, want %s", c.running, c.p.FixedVersion, c.p.AffectedVersions, got, c.want)
		}
	}
}
