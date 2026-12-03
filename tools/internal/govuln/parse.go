// SPDX-License-Identifier: Apache-2.0

package govuln

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Reachability levels, from govulncheck's symbol scan of a binary.
const (
	Called   = "called"   // a vulnerable function is reachable from the binary's code
	Imported = "imported" // the vulnerable package is linked, the function isn't reached
	Required = "required" // only the module is present
)

var levelRank = map[string]int{Required: 0, Imported: 1, Called: 2}

// Finding is one vulnerability in one binary. Every string is an ID, a
// module path, a version or a Go symbol, each checked against a pattern;
// the vulnerability database's summaries and details are never kept.
type Finding struct {
	ID      string   `json:"id"` // GO-YYYY-NNNN
	Aliases []string `json:"aliases,omitempty"`
	Module  string   `json:"module"`
	Found   string   `json:"found"`
	Fixed   string   `json:"fixed,omitempty"`
	Level   string   `json:"level"`
	Symbols []string `json:"symbols,omitempty"` // up to MaxSymbols, for called
}

// MaxSymbols per finding.
const MaxSymbols = 3

// Result is what govulncheck reported for one binary.
type Result struct {
	GoVersion      string    `json:"go_version,omitempty"`
	MainModule     string    `json:"main_module,omitempty"`
	Findings       []Finding `json:"findings"`
	ScannerVersion string    `json:"-"`
	DB             string    `json:"-"`
	DBModified     string    `json:"-"`
}

var (
	goIDRe    = regexp.MustCompile(`^GO-[0-9]{4}-[0-9]{4,6}$`)
	cveRe     = regexp.MustCompile(`^CVE-[0-9]{4}-[0-9]{4,7}$`)
	ghsaRe    = regexp.MustCompile(`^GHSA(-[23456789cfghjmpqrvwx]{4}){3}$`)
	moduleRe  = regexp.MustCompile(`^(stdlib|toolchain|[a-zA-Z0-9][a-zA-Z0-9._~-]*(/[a-zA-Z0-9._~+-]+){0,12})$`)
	versionRe = regexp.MustCompile(`^v?[0-9][0-9A-Za-z.+_-]{0,63}$`)
	goVerRe   = regexp.MustCompile(`^go[0-9]+(\.[0-9]+){0,2}([a-z]+[0-9]*)?$`)
	symbolRe  = regexp.MustCompile(`^[A-Za-z0-9_./*\[\]-]{1,160}$`)
	// PathRe: an image path GIDEON may be shown. Anything else is replaced.
	PathRe = regexp.MustCompile(`^/[A-Za-z0-9._+@/-]{1,200}$`)
)

// ErrNoConfig means the output had no config message: not govulncheck JSON.
var ErrNoConfig = errors.New("govulncheck output has no config message")

type message struct {
	Config *struct {
		ScannerVersion string `json:"scanner_version"`
		DB             string `json:"db"`
		DBLastModified string `json:"db_last_modified"`
	} `json:"config"`
	SBOM *struct {
		GoVersion string   `json:"go_version"`
		Roots     []string `json:"roots"`
	} `json:"SBOM"`
	OSV *struct {
		ID      string   `json:"id"`
		Aliases []string `json:"aliases"`
	} `json:"osv"`
	Finding *struct {
		OSV          string `json:"osv"`
		FixedVersion string `json:"fixed_version"`
		Trace        []struct {
			Module   string `json:"module"`
			Version  string `json:"version"`
			Package  string `json:"package"`
			Function string `json:"function"`
			Receiver string `json:"receiver"`
		} `json:"trace"`
	} `json:"finding"`
}

// Parse reads govulncheck's -format=json stream for one binary. Findings that
// fail a pattern are dropped; aliases are kept only if they are CVE or GHSA
// IDs.
func Parse(r io.Reader) (Result, error) {
	dec := json.NewDecoder(io.LimitReader(r, 64<<20))
	var res Result
	sawConfig := false
	aliases := map[string][]string{}
	byID := map[string]*Finding{}
	for {
		var m message
		if err := dec.Decode(&m); err == io.EOF {
			break
		} else if err != nil {
			return Result{}, fmt.Errorf("govulncheck output: %w", err)
		}
		switch {
		case m.Config != nil:
			sawConfig = true
			res.ScannerVersion, res.DB, res.DBModified = m.Config.ScannerVersion, m.Config.DB, m.Config.DBLastModified
		case m.SBOM != nil:
			if goVerRe.MatchString(m.SBOM.GoVersion) {
				res.GoVersion = m.SBOM.GoVersion
			}
			if len(m.SBOM.Roots) > 0 && moduleRe.MatchString(m.SBOM.Roots[0]) {
				res.MainModule = m.SBOM.Roots[0]
			}
		case m.OSV != nil:
			for _, a := range m.OSV.Aliases {
				if cveRe.MatchString(a) || ghsaRe.MatchString(a) {
					aliases[m.OSV.ID] = append(aliases[m.OSV.ID], a)
				}
			}
		case m.Finding != nil:
			f := m.Finding
			if !goIDRe.MatchString(f.OSV) || len(f.Trace) == 0 {
				continue
			}
			t := f.Trace[0]
			if !moduleRe.MatchString(t.Module) || !versionRe.MatchString(t.Version) {
				continue
			}
			level := Required
			switch {
			case t.Function != "":
				level = Called
			case t.Package != "":
				level = Imported
			}
			x := byID[f.OSV]
			if x == nil {
				x = &Finding{ID: f.OSV, Module: t.Module, Found: t.Version, Level: level}
				if versionRe.MatchString(f.FixedVersion) {
					x.Fixed = f.FixedVersion
				}
				byID[f.OSV] = x
			}
			if levelRank[level] > levelRank[x.Level] {
				x.Level = level
			}
			if level == Called && len(x.Symbols) < MaxSymbols {
				sym := t.Package + "."
				if t.Receiver != "" {
					sym += strings.TrimPrefix(t.Receiver, "*") + "."
				}
				sym += t.Function
				if symbolRe.MatchString(sym) && !slices.Contains(x.Symbols, sym) {
					x.Symbols = append(x.Symbols, sym)
				}
			}
		}
	}
	if !sawConfig {
		return Result{}, ErrNoConfig
	}
	res.Findings = []Finding{}
	for id, f := range byID {
		f.Aliases = aliases[id]
		sort.Strings(f.Aliases)
		res.Findings = append(res.Findings, *f)
	}
	sort.Slice(res.Findings, func(i, j int) bool {
		a, b := res.Findings[i], res.Findings[j]
		if levelRank[a.Level] != levelRank[b.Level] {
			return levelRank[a.Level] > levelRank[b.Level]
		}
		return a.ID < b.ID
	})
	return res, nil
}
