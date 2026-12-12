// SPDX-License-Identifier: Apache-2.0

// Package history keeps Familiar's narrow, purpose-built record of resource
// behaviour (OD-3, ADR-0008): daily per-workload distributions and a few
// 15-minute cluster aggregates in the control plane's SQLite database. It is
// operational evidence, never authorization, and not a time-series database.
package history

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
)

// Bounds is a versioned set of bucket boundaries. Buckets are geometric:
// bucket i holds values in (Lo·R^(i-1), Lo·R^i]; values ≤ Lo go to bucket 0.
// A reported quantile is a bucket's upper edge, so it overestimates the true
// value by less than a factor R (10% for R = 1.1): safe for sizing, and the
// method accounts for it instead of adding a separate margin for it.
type Bounds struct {
	Version string
	Lo, R   float64
	N       int // number of buckets; the last one is open-ended
}

var (
	// MemV1: 1 MiB … ~150 GiB in 10% steps.
	MemV1 = Bounds{Version: "mem-v1", Lo: 1 << 20, R: 1.1, N: 126}
	// CPUV1: 1 millicore … ~150 cores in 10% steps.
	CPUV1 = Bounds{Version: "cpu-v1", Lo: 0.001, R: 1.1, N: 126}
)

var boundsByVersion = map[string]Bounds{MemV1.Version: MemV1, CPUV1.Version: CPUV1}

func (b Bounds) index(v float64) int {
	if v <= b.Lo {
		return 0
	}
	i := int(math.Ceil(math.Log(v/b.Lo)/math.Log(b.R) - 1e-12))
	return min(i, b.N-1)
}

// Upper is bucket i's upper edge (+Inf for the last).
func (b Bounds) Upper(i int) float64 {
	if i >= b.N-1 {
		return math.Inf(1)
	}
	return b.Lo * math.Pow(b.R, float64(i))
}

// Hist is a mergeable distribution: sparse counts per bucket, the count, and
// the exact observed extremes (the max is kept separately, never estimated).
type Hist struct {
	Version string         `json:"v"`
	Counts  map[int]uint64 `json:"c"`
	N       uint64         `json:"n"`
	Max     float64        `json:"max"`
	Min     float64        `json:"min"`
}

func New(b Bounds) *Hist {
	return &Hist{Version: b.Version, Counts: map[int]uint64{}, Min: math.Inf(1)}
}

func (h *Hist) bounds() Bounds { return boundsByVersion[h.Version] }

// Add records one observation. NaN is not an observation (missing ≠ zero).
func (h *Hist) Add(v float64) {
	if math.IsNaN(v) || v < 0 {
		return
	}
	h.Counts[h.bounds().index(v)]++
	h.N++
	h.Max = math.Max(h.Max, v)
	h.Min = math.Min(h.Min, v)
}

// Merge adds o into h. Different bucket versions can't be merged.
func (h *Hist) Merge(o *Hist) error {
	if o == nil || o.N == 0 {
		return nil
	}
	if h.Version != o.Version {
		return fmt.Errorf("histogram versions differ: %s vs %s", h.Version, o.Version)
	}
	for i, c := range o.Counts {
		h.Counts[i] += c
	}
	h.N += o.N
	h.Max = math.Max(h.Max, o.Max)
	h.Min = math.Min(h.Min, o.Min)
	return nil
}

// Quantile returns the upper edge of the bucket holding the q-th observation
// (nearest rank), capped by the exact max. NaN when empty.
func (h *Hist) Quantile(q float64) float64 {
	if h.N == 0 {
		return math.NaN()
	}
	rank := uint64(math.Ceil(q * float64(h.N)))
	rank = max(rank, 1)
	idx := make([]int, 0, len(h.Counts))
	for i := range h.Counts {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	var cum uint64
	for _, i := range idx {
		cum += h.Counts[i]
		if cum >= rank {
			return math.Min(h.bounds().Upper(i), h.Max)
		}
	}
	return h.Max
}

type histAlias Hist

func Decode(s string) (*Hist, error) {
	var a histAlias
	if err := json.Unmarshal([]byte(s), &a); err != nil {
		return nil, err
	}
	h := Hist(a)
	if _, ok := boundsByVersion[h.Version]; !ok {
		return nil, fmt.Errorf("unknown bucket version %q", h.Version)
	}
	if h.Counts == nil {
		h.Counts = map[int]uint64{}
	}
	if h.N == 0 {
		h.Min = math.Inf(1)
	}
	return &h, nil
}

func (h *Hist) Encode() string {
	min := h.Min
	if math.IsInf(min, 1) {
		h.Min = 0
	}
	b, _ := json.Marshal((*histAlias)(h))
	h.Min = min
	return string(b)
}
