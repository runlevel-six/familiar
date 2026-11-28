// SPDX-License-Identifier: Apache-2.0

// Package vulnintel is the exploit intelligence that the vuln-intel CronJob
// fetches and vuln-read reads (design §6.1): CISA's Known Exploited
// Vulnerabilities catalog (KEV) and FIRST's Exploit Prediction Scoring
// System (EPSS). Only structured fields are kept: IDs, dates, scores and
// KEV's ransomware flag. KEV's names, descriptions, required actions and
// notes are prose written by third parties and are never decoded.
//
// Both sides validate: the fetcher before writing, and the reader on load
// (the ConfigMap could be edited by anyone allowed to, so it is input too).
package vulnintel

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// FormatVersion is bumped when Intel changes incompatibly.
const FormatVersion = 1

// ConfigMapKey is the key in the ConfigMap that holds the JSON.
const ConfigMapKey = "intel.json"

// Sanity floors: a feed smaller than this is truncated or wrong, and
// writing it would silently drop real KEV entries or scores.
const (
	MinKEVEntries = 1000
	MinEPSSRows   = 200000
)

// MaxBytes keeps the JSON well under the API server's 1 MiB object limit.
const MaxBytes = 900 << 10

// Intel is what the ConfigMap holds.
type Intel struct {
	Format    int       `json:"format"`
	FetchedAt time.Time `json:"fetched_at"`
	KEV       KEV       `json:"kev"`
	EPSS      EPSS      `json:"epss"`
}

// KEV is the whole catalog, reduced to IDs and two fields.
type KEV struct {
	CatalogVersion string              `json:"catalog_version"`
	Released       string              `json:"released"` // YYYY-MM-DD
	Entries        map[string]KEVEntry `json:"entries"`
}

// KEVEntry is one known-exploited vulnerability.
type KEVEntry struct {
	Added      string `json:"added"` // YYYY-MM-DD
	Ransomware bool   `json:"ransomware,omitempty"`
}

// EPSS holds scores for the IDs that were in the scan reports when fetched.
type EPSS struct {
	ModelVersion string `json:"model_version"`
	ScoreDate    string `json:"score_date"` // YYYY-MM-DD
	// Rows is how many scores the whole feed had (a sanity record).
	Rows   int              `json:"rows"`
	Scores map[string]Score `json:"scores"`
}

// Score is an EPSS probability and its percentile, both in [0,1]. It is
// stored as a two-element array to keep the ConfigMap small.
type Score [2]float64

// Probability is the chance of exploitation activity in the next 30 days.
func (s Score) Probability() float64 { return s[0] }

// Percentile is the score's rank among all scored CVEs.
func (s Score) Percentile() float64 { return s[1] }

var (
	reCVE     = regexp.MustCompile(`^CVE-[0-9]{4}-[0-9]{4,7}$`)
	reDate    = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
	reVersion = regexp.MustCompile(`^[A-Za-z0-9._-]{1,32}$`)
)

// ValidCVE says whether id is a well-formed CVE ID.
func ValidCVE(id string) bool { return reCVE.MatchString(id) }

func date(s string) (string, bool) {
	if len(s) >= 10 && reDate.MatchString(s[:10]) {
		if _, err := time.Parse("2006-01-02", s[:10]); err == nil {
			return s[:10], true
		}
	}
	return "", false
}

func unit(f float64) bool { return f >= 0 && f <= 1 }

// ParseKEV reads CISA's KEV JSON feed. Entries that don't validate are
// dropped and counted; only the ID, date added and ransomware flag are read.
func ParseKEV(r io.Reader) (KEV, int, error) {
	var raw struct {
		CatalogVersion  string `json:"catalogVersion"`
		DateReleased    string `json:"dateReleased"`
		Vulnerabilities []struct {
			CVE        string `json:"cveID"`
			DateAdded  string `json:"dateAdded"`
			Ransomware string `json:"knownRansomwareCampaignUse"`
		} `json:"vulnerabilities"`
	}
	if err := json.NewDecoder(r).Decode(&raw); err != nil {
		return KEV{}, 0, fmt.Errorf("KEV: %w", err)
	}
	k := KEV{Entries: map[string]KEVEntry{}}
	if reVersion.MatchString(raw.CatalogVersion) {
		k.CatalogVersion = raw.CatalogVersion
	}
	k.Released, _ = date(raw.DateReleased)
	dropped := 0
	for _, v := range raw.Vulnerabilities {
		id := strings.TrimSpace(v.CVE)
		added, ok := date(v.DateAdded)
		if !ValidCVE(id) || !ok {
			dropped++
			continue
		}
		k.Entries[id] = KEVEntry{Added: added, Ransomware: strings.EqualFold(strings.TrimSpace(v.Ransomware), "Known")}
	}
	if len(k.Entries) < MinKEVEntries {
		return KEV{}, dropped, fmt.Errorf("KEV: only %d valid entries (expected at least %d): truncated or changed feed", len(k.Entries), MinKEVEntries)
	}
	return k, dropped, nil
}

// ParseEPSS reads the gzipped daily EPSS CSV and keeps the scores for the
// IDs in want. Every row is still validated and counted, so a truncated feed
// is caught even when the IDs wanted are near its start.
func ParseEPSS(gz io.Reader, want map[string]bool, maxBytes int64) (EPSS, int, error) {
	zr, err := gzip.NewReader(gz)
	if err != nil {
		return EPSS{}, 0, fmt.Errorf("EPSS: %w", err)
	}
	defer zr.Close()
	lr := &io.LimitedReader{R: zr, N: maxBytes + 1}
	sc := bufio.NewScanner(lr)
	sc.Buffer(make([]byte, 0, 64<<10), 64<<10)
	e := EPSS{Scores: map[string]Score{}}
	dropped, line := 0, 0
	for sc.Scan() {
		line++
		t := sc.Text()
		if line == 1 && strings.HasPrefix(t, "#") {
			// #model_version:v2026.06.15,score_date:2026-11-28T12:00:21Z
			for f := range strings.SplitSeq(strings.TrimPrefix(t, "#"), ",") {
				k, v, _ := strings.Cut(f, ":")
				switch k {
				case "model_version":
					if reVersion.MatchString(v) {
						e.ModelVersion = v
					}
				case "score_date":
					e.ScoreDate, _ = date(v)
				}
			}
			continue
		}
		if t == "cve,epss,percentile" {
			continue
		}
		f := strings.Split(t, ",")
		if len(f) != 3 || !ValidCVE(f[0]) {
			dropped++
			continue
		}
		p, err1 := strconv.ParseFloat(f[1], 64)
		q, err2 := strconv.ParseFloat(f[2], 64)
		if err1 != nil || err2 != nil || !unit(p) || !unit(q) {
			dropped++
			continue
		}
		e.Rows++
		if want[f[0]] {
			e.Scores[f[0]] = Score{p, q}
		}
	}
	if err := sc.Err(); err != nil {
		return EPSS{}, dropped, fmt.Errorf("EPSS: %w", err)
	}
	if lr.N <= 0 {
		return EPSS{}, dropped, fmt.Errorf("EPSS: decompressed feed larger than %d bytes", maxBytes)
	}
	if e.Rows < MinEPSSRows {
		return EPSS{}, dropped, fmt.Errorf("EPSS: only %d valid rows (expected at least %d): truncated or changed feed", e.Rows, MinEPSSRows)
	}
	if e.ScoreDate == "" {
		return EPSS{}, dropped, errors.New("EPSS: no score_date in the header")
	}
	return e, dropped, nil
}

// Marshal encodes intel, refusing anything over MaxBytes.
func Marshal(in Intel) ([]byte, error) {
	in.Format = FormatVersion
	b, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	if len(b) > MaxBytes {
		return nil, fmt.Errorf("intel is %d bytes, over the %d limit", len(b), MaxBytes)
	}
	return b, nil
}

// Load decodes and re-validates intel read back from the ConfigMap. Invalid
// entries are dropped, not trusted.
func Load(b []byte) (Intel, error) {
	if len(b) > MaxBytes {
		return Intel{}, fmt.Errorf("intel is %d bytes, over the %d limit", len(b), MaxBytes)
	}
	var in Intel
	if err := json.Unmarshal(b, &in); err != nil {
		return Intel{}, err
	}
	if in.Format != FormatVersion {
		return Intel{}, fmt.Errorf("intel format %d, expected %d", in.Format, FormatVersion)
	}
	if !reVersion.MatchString(in.KEV.CatalogVersion) {
		in.KEV.CatalogVersion = ""
	}
	if !reVersion.MatchString(in.EPSS.ModelVersion) {
		in.EPSS.ModelVersion = ""
	}
	in.KEV.Released, _ = date(in.KEV.Released)
	in.EPSS.ScoreDate, _ = date(in.EPSS.ScoreDate)
	kev := map[string]KEVEntry{}
	for id, e := range in.KEV.Entries {
		if a, ok := date(e.Added); ok && ValidCVE(id) {
			kev[id] = KEVEntry{Added: a, Ransomware: e.Ransomware}
		}
	}
	in.KEV.Entries = kev
	sc := map[string]Score{}
	for id, s := range in.EPSS.Scores {
		if ValidCVE(id) && unit(s[0]) && unit(s[1]) {
			sc[id] = s
		}
	}
	in.EPSS.Scores = sc
	return in, nil
}
