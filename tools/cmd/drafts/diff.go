// SPDX-License-Identifier: Apache-2.0

package main

import "strings"

// DiffLine is one line of a line diff: Op is ' ', '-' or '+'.
type DiffLine struct {
	Op   byte
	Text string
}

// maxDiffCells bounds the LCS table (lines a × lines b).
const maxDiffCells = 16 << 20

// diff returns a line diff of a and b by longest common subsequence, or nil
// and false when the two are too large to compare.
func diff(a, b string) ([]DiffLine, bool) {
	x, y := strings.Split(a, "\n"), strings.Split(b, "\n")
	// Trim the common head and tail first: versions of a draft mostly agree.
	pre := 0
	for pre < len(x) && pre < len(y) && x[pre] == y[pre] {
		pre++
	}
	suf := 0
	for suf < len(x)-pre && suf < len(y)-pre && x[len(x)-1-suf] == y[len(y)-1-suf] {
		suf++
	}
	mx, my := x[pre:len(x)-suf], y[pre:len(y)-suf]
	if len(mx)*len(my) > maxDiffCells {
		return nil, false
	}
	// lcs[i][j]: LCS length of mx[i:] and my[j:].
	lcs := make([][]int32, len(mx)+1)
	for i := range lcs {
		lcs[i] = make([]int32, len(my)+1)
	}
	for i := len(mx) - 1; i >= 0; i-- {
		for j := len(my) - 1; j >= 0; j-- {
			if mx[i] == my[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	var out []DiffLine
	for _, l := range x[:pre] {
		out = append(out, DiffLine{' ', l})
	}
	i, j := 0, 0
	for i < len(mx) || j < len(my) {
		switch {
		case i < len(mx) && j < len(my) && mx[i] == my[j]:
			out = append(out, DiffLine{' ', mx[i]})
			i++
			j++
		case i < len(mx) && (j == len(my) || lcs[i+1][j] >= lcs[i][j+1]):
			out = append(out, DiffLine{'-', mx[i]})
			i++
		default:
			out = append(out, DiffLine{'+', my[j]})
			j++
		}
	}
	for _, l := range x[len(x)-suf:] {
		out = append(out, DiffLine{' ', l})
	}
	return out, true
}
