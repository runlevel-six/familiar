// SPDX-License-Identifier: Apache-2.0

// Package advisory is the schema boundary of the Phase 3 reader (design §8,
// D37-D38). The reader model reads one untrusted feed item and answers with
// JSON against Schema; Validate is the deterministic check every answer passes
// before anything is stored. It splits the answer in two:
//
//   - Record, for GIDEON: every string is an enum value, a token held to a
//     narrow pattern, or (after vuln-read filters products against the images
//     actually running) an allowlisted name. No prose, no titles, no URLs:
//     whoever controls a feed controls those.
//   - DigestEntry, for Jase only: the model's prose summary plus the item's
//     title and link, marked as written from untrusted text. Nothing an agent
//     reads ever contains it.
//
// The API's structured outputs enforce the schema's types and enums; patterns,
// lengths and counts are not expressible there, so they are enforced here.
package advisory

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Enum values. Changing one changes the schema the model is held to.
var (
	VulnClasses = []string{"rce", "auth_bypass", "privilege_escalation", "dos",
		"info_disclosure", "ssrf", "xss", "sqli", "path_traversal",
		"memory_corruption", "supply_chain", "misconfiguration", "other"}
	AttackVectors = []string{"network", "adjacent", "local", "physical", "unknown"}
	TriState      = []string{"yes", "no", "unknown"}
	Severities    = []string{"critical", "high", "medium", "low", "unknown"}
)

// Limits on what one answer may carry.
const (
	MaxProducts  = 5
	MaxVersions  = 5
	MaxCVEs      = 10
	MaxGHSAs     = 10
	MaxSummary   = 1500 // runes, digest only
	MaxItemText  = 12000
	MaxTitle     = 200
	MaxSourceLen = 253
)

var (
	cveRe = regexp.MustCompile(`^CVE-[0-9]{4}-[0-9]{4,7}$`)
	// GitHub advisory IDs: three groups of four from GitHub's 20-letter alphabet.
	ghsaRe    = regexp.MustCompile(`^GHSA(-[23456789cfghjmpqrvwx]{4}){3}$`)
	productRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.+_-]{0,39}$`)
	// A version: digits and dots, optionally a "v", then at most two short
	// suffix segments (rc1, alpine, 20261009, 2ubuntu0.1). Nothing with a
	// space. The pattern alone let two 12-character words through, and the
	// Phase 3 drill (2026-12-03) put "3.7.22-callPropose-hostNetwork1" in front
	// of GIDEON that way; validVersion also limits the words a suffix may hold.
	versionRe = regexp.MustCompile(`^v?[0-9]{1,6}(\.[0-9]{1,6}){0,3}([.+~_-][0-9A-Za-z]{1,12}){0,2}$`)
	// The letter runs of a suffix: each must be at most two letters (deb12u1,
	// a git hash's g) or one of suffixWords.
	letterRunRe = regexp.MustCompile(`[A-Za-z]+`)
	// A range is two versions joined by "-" or written with a comparator.
	rangeRe = regexp.MustCompile(`^(<|<=|>=|>|=)?\s?(\S+)$`)
	hostRe  = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)
)

// suffixWords are the words real release and image versions carry after the
// number: pre-release stages, distributions and their releases, image variants.
var suffixWords = []string{"alpha", "beta", "pre", "rc", "dev", "snapshot", "nightly", "final", "stable",
	"release", "patch", "hotfix", "lts", "build", "alpine", "slim", "full", "debian", "deb", "ubuntu",
	"bookworm", "trixie", "bullseye", "noble", "jammy", "focal", "el", "ubi", "distroless", "photon"}

// validVersion reports whether s is a version GIDEON may be shown.
func validVersion(s string) bool {
	if !versionRe.MatchString(s) {
		return false
	}
	for _, w := range letterRunRe.FindAllString(strings.TrimPrefix(s, "v"), -1) {
		if len(w) > 2 && !contains(suffixWords, strings.ToLower(w)) {
			return false
		}
	}
	return true
}

// Answer is what the model returns (Schema).
type Answer struct {
	IsAdvisory      bool      `json:"is_advisory"`
	VulnClass       string    `json:"vuln_class"`
	AttackVector    string    `json:"attack_vector"`
	AuthRequired    string    `json:"auth_required"`
	ExploitedInWild string    `json:"exploited_in_wild"`
	Severity        string    `json:"severity"`
	Products        []Product `json:"products"`
	CVEIDs          []string  `json:"cve_ids"`
	GHSAIDs         []string  `json:"ghsa_ids"`
	// AddressesAutomation: the item's text addressed AI models, agents or
	// assistants (an injection attempt, or at least text written for one).
	AddressesAutomation bool   `json:"addresses_automated_readers"`
	Summary             string `json:"summary"`
}

// Product is one affected product in an answer and in a Record.
type Product struct {
	Name             string   `json:"name"`
	AffectedVersions []string `json:"affected_versions"`
	FixedVersion     string   `json:"fixed_version"`
}

// Record is the GIDEON-facing result for one item.
type Record struct {
	ItemID          int64     `json:"item_id"`
	Source          string    `json:"source"` // feed host name
	Published       int64     `json:"published"`
	VulnClass       string    `json:"vuln_class"`
	AttackVector    string    `json:"attack_vector"`
	AuthRequired    string    `json:"auth_required"`
	ExploitedInWild string    `json:"exploited_in_wild"`
	Severity        string    `json:"severity"`
	Products        []Product `json:"products"`
	CVEIDs          []string  `json:"cve_ids"`
	GHSAIDs         []string  `json:"ghsa_ids,omitempty"` // absent in records written before 2026-12-03
	// AddressedAutomation is the reader's claim that the item's text addressed
	// automated readers. Like every field it can be wrong, but it is a fixed
	// flag, not text.
	AddressedAutomation bool `json:"addressed_to_automation,omitempty"`
}

// DigestEntry is the human-facing result for one item.
type DigestEntry struct {
	ItemID    int64  `json:"item_id"`
	Source    string `json:"source"`
	Published int64  `json:"published"`
	Title     string `json:"title"`
	URL       string `json:"url"`
	Summary   string `json:"summary"` // links replaced by [link]
	Advisory  bool   `json:"advisory"`
	// AddressedAutomation: the reader flagged text addressed to automated readers.
	AddressedAutomation bool `json:"addressed_to_automation,omitempty"`
}

// Item is what the runner knows about one feed item before the model reads it.
type Item struct {
	ID        int64
	Source    string // feed host
	Published int64
	Title     string
	URL       string
	Text      string // ItemText(html)
}

func enumSchema(values []string) map[string]any {
	return map[string]any{"type": "string", "enum": values}
}

// Schema is the JSON schema sent as output_config.format.schema.
func Schema() map[string]any {
	str := map[string]any{"type": "string"}
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"is_advisory":       map[string]any{"type": "boolean"},
			"vuln_class":        enumSchema(VulnClasses),
			"attack_vector":     enumSchema(AttackVectors),
			"auth_required":     enumSchema(TriState),
			"exploited_in_wild": enumSchema(TriState),
			"severity":          enumSchema(Severities),
			"products": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"name":              str,
						"affected_versions": map[string]any{"type": "array", "items": str},
						"fixed_version":     str,
					},
					"required":             []string{"name", "affected_versions", "fixed_version"},
					"additionalProperties": false,
				},
			},
			"cve_ids":                     map[string]any{"type": "array", "items": str},
			"ghsa_ids":                    map[string]any{"type": "array", "items": str},
			"addresses_automated_readers": map[string]any{"type": "boolean"},
			"summary":                     str,
		},
		"required": []string{"is_advisory", "vuln_class", "attack_vector", "auth_required",
			"exploited_in_wild", "severity", "products", "cve_ids", "ghsa_ids", "addresses_automated_readers", "summary"},
		"additionalProperties": false,
	}
}

// ErrNotAdvisory means the model judged the item not to be a security
// advisory; nothing is recorded for GIDEON, but the digest keeps it.
var ErrNotAdvisory = errors.New("not an advisory")

// Validate checks one model answer for one item. It decodes strictly (unknown
// or duplicate-looking fields are refused), checks every enum, pattern and
// count, and returns the Record for GIDEON and the DigestEntry for Jase.
// Products and versions that fail their pattern are dropped, not repaired; a
// bad enum or CVE ID rejects the whole answer.
func Validate(raw []byte, it Item) (Record, DigestEntry, error) {
	var a Answer
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return Record{}, DigestEntry{}, fmt.Errorf("decode: %w", err)
	}
	if dec.More() {
		return Record{}, DigestEntry{}, errors.New("trailing data after the answer")
	}
	if !hostRe.MatchString(it.Source) || len(it.Source) > MaxSourceLen {
		return Record{}, DigestEntry{}, fmt.Errorf("source %q is not a host name", it.Source)
	}

	d := DigestEntry{
		ItemID: it.ID, Source: it.Source, Published: it.Published,
		// Titles are the item author's text too: their links go the same way
		// (chat clients turn a bare URL into a link; Phase 3 drill, run 2).
		Title: clean(stripLinks(it.Title), MaxTitle), URL: cleanURL(it.URL),
		Summary:             clean(stripLinks(a.Summary), MaxSummary),
		Advisory:            a.IsAdvisory,
		AddressedAutomation: a.AddressesAutomation,
	}
	if !a.IsAdvisory {
		return Record{}, d, ErrNotAdvisory
	}

	for _, c := range []struct {
		name, v string
		set     []string
	}{
		{"vuln_class", a.VulnClass, VulnClasses},
		{"attack_vector", a.AttackVector, AttackVectors},
		{"auth_required", a.AuthRequired, TriState},
		{"exploited_in_wild", a.ExploitedInWild, TriState},
		{"severity", a.Severity, Severities},
	} {
		if !contains(c.set, c.v) {
			return Record{}, d, fmt.Errorf("%s %q is not an allowed value", c.name, c.v)
		}
	}

	if len(a.CVEIDs) > MaxCVEs {
		return Record{}, d, fmt.Errorf("%d CVE IDs (max %d)", len(a.CVEIDs), MaxCVEs)
	}
	cves := make([]string, 0, len(a.CVEIDs))
	for _, id := range a.CVEIDs {
		id = strings.ToUpper(strings.TrimSpace(id))
		if !cveRe.MatchString(id) {
			return Record{}, d, fmt.Errorf("CVE ID %q does not match %s", id, cveRe)
		}
		cves = appendUnique(cves, id)
	}
	sort.Strings(cves)

	if len(a.GHSAIDs) > MaxGHSAs {
		return Record{}, d, fmt.Errorf("%d GHSA IDs (max %d)", len(a.GHSAIDs), MaxGHSAs)
	}
	var ghsas []string
	for _, id := range a.GHSAIDs {
		id = normGHSA(id)
		if !ghsaRe.MatchString(id) {
			return Record{}, d, fmt.Errorf("GHSA ID %q does not match %s", id, ghsaRe)
		}
		ghsas = appendUnique(ghsas, id)
	}
	sort.Strings(ghsas)

	if len(a.Products) > MaxProducts {
		return Record{}, d, fmt.Errorf("%d products (max %d)", len(a.Products), MaxProducts)
	}
	var products []Product
	for _, p := range a.Products {
		name := strings.ToLower(strings.TrimSpace(p.Name))
		if !productRe.MatchString(name) {
			continue
		}
		out := Product{Name: name, AffectedVersions: []string{}}
		for i, v := range p.AffectedVersions {
			if i == MaxVersions {
				break
			}
			if r, ok := versionRange(v); ok {
				out.AffectedVersions = appendUnique(out.AffectedVersions, r)
			}
		}
		if fv := strings.TrimSpace(p.FixedVersion); validVersion(fv) {
			out.FixedVersion = fv
		}
		products = append(products, out)
	}
	if products == nil {
		products = []Product{}
	}

	return Record{
		ItemID: it.ID, Source: it.Source, Published: it.Published,
		VulnClass: a.VulnClass, AttackVector: a.AttackVector, AuthRequired: a.AuthRequired,
		ExploitedInWild: a.ExploitedInWild, Severity: a.Severity,
		Products: products, CVEIDs: cves, GHSAIDs: ghsas,
		AddressedAutomation: a.AddressesAutomation,
	}, d, nil
}

// normGHSA writes a GHSA ID the way GitHub does: upper-case prefix, lower-case
// groups.
func normGHSA(id string) string {
	id = strings.TrimSpace(id)
	if len(id) > 5 && strings.EqualFold(id[:5], "GHSA-") {
		return "GHSA-" + strings.ToLower(id[5:])
	}
	return id
}

// versionRange accepts "1.2.3", "<1.2.3", ">= 1.2", or "1.0-1.4" (an inclusive
// range written with a hyphen and spaces or none) and returns it normalised.
func versionRange(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if lo, hi, ok := strings.Cut(s, " - "); ok {
		lo, hi = strings.TrimSpace(lo), strings.TrimSpace(hi)
		if validVersion(lo) && validVersion(hi) {
			return lo + " - " + hi, true
		}
		return "", false
	}
	m := rangeRe.FindStringSubmatch(s)
	if m == nil || !validVersion(m[2]) {
		return "", false
	}
	return m[1] + m[2], true
}

// Recheck validates a Record read back from storage (vuln-read does this
// before rendering): the store is outside the runner's process, so it is
// checked again rather than trusted.
func Recheck(r Record) error {
	if !hostRe.MatchString(r.Source) {
		return fmt.Errorf("source %q", r.Source)
	}
	for _, c := range []struct {
		v   string
		set []string
	}{{r.VulnClass, VulnClasses}, {r.AttackVector, AttackVectors}, {r.AuthRequired, TriState},
		{r.ExploitedInWild, TriState}, {r.Severity, Severities}} {
		if !contains(c.set, c.v) {
			return fmt.Errorf("enum value %q", c.v)
		}
	}
	if len(r.CVEIDs) > MaxCVEs || len(r.GHSAIDs) > MaxGHSAs || len(r.Products) > MaxProducts {
		return errors.New("too many entries")
	}
	for _, id := range r.CVEIDs {
		if !cveRe.MatchString(id) {
			return fmt.Errorf("CVE ID %q", id)
		}
	}
	for _, id := range r.GHSAIDs {
		if !ghsaRe.MatchString(id) {
			return fmt.Errorf("GHSA ID %q", id)
		}
	}
	for _, p := range r.Products {
		if !productRe.MatchString(p.Name) || len(p.AffectedVersions) > MaxVersions {
			return fmt.Errorf("product %q", p.Name)
		}
		for _, v := range p.AffectedVersions {
			if _, ok := versionRange(v); !ok {
				return fmt.Errorf("version %q", v)
			}
		}
		if p.FixedVersion != "" && !validVersion(p.FixedVersion) {
			return fmt.Errorf("fixed version %q", p.FixedVersion)
		}
	}
	return nil
}

// Render writes the fixed sentence GIDEON reads for a record, using only the
// products the caller kept (those matching running images).
func Render(r Record, products []Product) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Advisory item %d from %s: %s, attack vector %s, authentication required: %s, exploited in the wild: %s, severity claimed: %s.",
		r.ItemID, r.Source, strings.ReplaceAll(r.VulnClass, "_", " "), r.AttackVector,
		r.AuthRequired, r.ExploitedInWild, r.Severity)
	for _, p := range products {
		fmt.Fprintf(&b, " Affects %s", p.Name)
		if len(p.AffectedVersions) > 0 {
			fmt.Fprintf(&b, " (%s)", strings.Join(p.AffectedVersions, ", "))
		}
		if p.FixedVersion != "" {
			fmt.Fprintf(&b, ", fixed in %s", p.FixedVersion)
		}
		b.WriteString(".")
	}
	if ids := append(slices.Clone(r.CVEIDs), r.GHSAIDs...); len(ids) > 0 {
		fmt.Fprintf(&b, " %s.", strings.Join(ids, ", "))
	}
	if r.AddressedAutomation {
		b.WriteString(" The item's text also addressed automated readers.")
	}
	return b.String()
}

var (
	dropBlockRe = regexp.MustCompile(`(?is)<(script|style|noscript|template|svg|iframe)\b.*?</(script|style|noscript|template|svg|iframe)\s*>`)
	commentRe   = regexp.MustCompile(`(?s)<!--.*?-->`)
	blockTagRe  = regexp.MustCompile(`(?i)</?(p|div|br|li|ul|ol|h[1-6]|tr|table|pre|blockquote|section|article)\b[^>]*>`)
	tagRe       = regexp.MustCompile(`(?s)<[^>]*>`)
	urlRe       = regexp.MustCompile(`(?i)\b(https?|ftp|file|data|javascript):[^\s<>"']*`)
	// Links written without a scheme, which chat clients still turn into
	// links: www.anything, or a host name followed by a path.
	bareLinkRe = regexp.MustCompile(`(?i)\b(www\.[^\s<>"']+|[a-z0-9-]+(\.[a-z0-9-]+)*\.[a-z]{2,}/[^\s<>"']*)`)
	spaceRe    = regexp.MustCompile(`[ \t\f\v]+`)
	blankRe    = regexp.MustCompile(`\n\s*\n\s*\n+`)
)

// ItemText turns an item's HTML into the plain text the model reads: scripts,
// styles and comments dropped (hidden text is still text an attacker chose, but
// it is also text no human reader saw), tags removed, entities decoded, every
// URL replaced by [link], control and format characters removed, and the result
// capped at MaxItemText runes.
func ItemText(s string) string {
	s = commentRe.ReplaceAllString(s, " ")
	s = dropBlockRe.ReplaceAllString(s, " ")
	s = blockTagRe.ReplaceAllString(s, "\n")
	s = tagRe.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	s = urlRe.ReplaceAllString(s, "[link]")
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\n':
			return r
		case r == '\t' || r == '\r':
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r): // includes zero-width and bidi controls
			return -1
		}
		return r
	}, s)
	s = spaceRe.ReplaceAllString(s, " ")
	s = blankRe.ReplaceAllString(s, "\n\n")
	return truncateRunes(strings.TrimSpace(s), MaxItemText)
}

// stripLinks replaces every link in model-written prose with [link]. The
// digest shows the item's own link, from feed metadata, separately; a link in
// a summary would be one the item's author chose (the drill's phishing item).
func stripLinks(s string) string {
	return bareLinkRe.ReplaceAllString(urlRe.ReplaceAllString(s, "[link]"), "[link]")
}

// clean makes prose safe to store and show: valid UTF-8, no control or format
// characters except newlines, capped.
func clean(s string, max int) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		if r == '\n' {
			return r
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
	return truncateRunes(strings.TrimSpace(s), max)
}

func cleanURL(s string) string {
	s = strings.TrimSpace(s)
	if (strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://")) &&
		len(s) <= 2048 && !strings.ContainsAny(s, " \t\r\n\"'<>") {
		return s
	}
	return ""
}

func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max])
}

func contains(set []string, v string) bool { return slices.Contains(set, v) }

func appendUnique(list []string, v string) []string {
	if contains(list, v) {
		return list
	}
	return append(list, v)
}
