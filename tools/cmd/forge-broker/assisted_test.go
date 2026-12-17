// SPDX-License-Identifier: Apache-2.0

package main

import "testing"

// A builder's commit never signs off, and always says it was assisted
// (ADR-0014 amendment, 2026-12-17).
func TestAssisted(t *testing.T) {
	for in, want := range map[string]string{
		"Add X":                             "Add X\n\nAssisted-by: Familiar (GIDEON)\n",
		"Add X\n\nWhy.\n":                   "Add X\n\nWhy.\n\nAssisted-by: Familiar (GIDEON)\n",
		"Add X\n\nSigned-off-by: A <a@x>\n": "Add X\n\nAssisted-by: Familiar (GIDEON)\n",
		"Add X\n\nRefs: #3\nSigned-off-by: A <a@x>":       "Add X\n\nRefs: #3\nAssisted-by: Familiar (GIDEON)\n",
		"Add X\n\nAssisted-by: Familiar (GIDEON)\n":       "Add X\n\nAssisted-by: Familiar (GIDEON)\n",
		"Add X\n\nThe ratio: 3 to 1 holds.\nSecond line.": "Add X\n\nThe ratio: 3 to 1 holds.\nSecond line.\n\nAssisted-by: Familiar (GIDEON)\n",
		"": "Assisted-by: Familiar (GIDEON)\n",
	} {
		if got := assisted(in); got != want {
			t.Errorf("assisted(%q) = %q, want %q", in, got, want)
		}
	}
}
