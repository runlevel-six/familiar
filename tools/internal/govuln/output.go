// SPDX-License-Identifier: Apache-2.0

package govuln

// ConfigMapKey holds the results in the govuln ConfigMap.
const ConfigMapKey = "govuln.json"

// Output is the govuln ConfigMap's ConfigMapKey: the CronJob writes it,
// vuln-read reads it.
type Output struct {
	GeneratedAt    string        `json:"generated_at"`
	ScannerVersion string        `json:"scanner_version,omitempty"`
	DBModified     string        `json:"db_last_modified,omitempty"`
	Images         []ImageResult `json:"images"`
	Truncated      string        `json:"truncated,omitempty"`
}

// ImageResult is one running image digest.
type ImageResult struct {
	Images   []string       `json:"images"` // pod spec references that resolved to it
	Digest   string         `json:"digest"`
	Status   string         `json:"status"` // ok, no_go, pending, or why it couldn't be checked
	Binaries []BinaryResult `json:"binaries,omitempty"`
}

// BinaryResult is one Go binary in an image.
type BinaryResult struct {
	Path string `json:"path"`
	Result
	Error string `json:"error,omitempty"`
}

// Valid rechecks a finding read back from storage: every string against its
// pattern, the level against the three values. The ConfigMap is outside the
// reader's process, so it is checked again rather than trusted.
func Valid(f Finding) bool {
	if !goIDRe.MatchString(f.ID) || !moduleRe.MatchString(f.Module) || !versionRe.MatchString(f.Found) {
		return false
	}
	if f.Fixed != "" && !versionRe.MatchString(f.Fixed) {
		return false
	}
	if _, ok := levelRank[f.Level]; !ok || len(f.Symbols) > MaxSymbols {
		return false
	}
	for _, a := range f.Aliases {
		if !cveRe.MatchString(a) && !ghsaRe.MatchString(a) {
			return false
		}
	}
	for _, s := range f.Symbols {
		if !symbolRe.MatchString(s) {
			return false
		}
	}
	return true
}
