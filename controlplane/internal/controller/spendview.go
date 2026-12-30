// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"regexp"
	"sort"
	"time"
)

// SpentSince is what model calls have cost since t, by the control plane's
// own ledger: settled calls at their cost, calls in progress at their hold.
func (c *Controller) SpentSince(ctx context.Context, t time.Time) (float64, error) {
	var usd float64
	err := c.db.QueryRowContext(ctx, `SELECT COALESCE(sum(CASE status WHEN 'settled' THEN charged_usd ELSE reserved_usd END),0) FROM spend WHERE created_ns>=?`,
		t.UnixNano()).Scan(&usd)
	return usd, err
}

// BuildCost says what finished builds of one repository have cost, so the
// owner sees it before approving the next.
type BuildCost struct {
	Repo    string  `json:"repo"`
	Release bool    `json:"release"` // builds that prepare a release or a deploy, far smaller than a feature
	Builds  int     `json:"builds"`
	Low     float64 `json:"low_usd"`
	Typical float64 `json:"typical_usd"` // the median
	High    float64 `json:"high_usd"`
}

// costSample: how many of a repository's latest builds an estimate uses.
const costSample = 10

var releaseRe = regexp.MustCompile(`(?i)^\s*(prepare (the )?)?(release|deploy)\b`)

// IsRelease: an objective that prepares a release or a deploy.
func IsRelease(objective string) bool { return releaseRe.MatchString(objective) }

func (c *Controller) BuildCosts(ctx context.Context) ([]BuildCost, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT b.repo, a.objective, a.spent_usd FROM builds b JOIN assignments a ON a.id=b.assignment_id
		WHERE a.state='completed' AND a.spent_usd>0 ORDER BY b.created_ns DESC LIMIT 500`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type key struct {
		repo    string
		release bool
	}
	by := map[key][]float64{}
	for rows.Next() {
		var repo, objective string
		var usd float64
		if err := rows.Scan(&repo, &objective, &usd); err != nil {
			return nil, err
		}
		if k := (key{repo, IsRelease(objective)}); len(by[k]) < costSample {
			by[k] = append(by[k], usd)
		}
	}
	out := []BuildCost{}
	for k, v := range by {
		sort.Float64s(v)
		out = append(out, BuildCost{Repo: k.repo, Release: k.release, Builds: len(v), Low: v[0], Typical: v[len(v)/2], High: v[len(v)-1]})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Repo != out[j].Repo {
			return out[i].Repo < out[j].Repo
		}
		return !out[i].Release && out[j].Release
	})
	return out, rows.Err()
}
