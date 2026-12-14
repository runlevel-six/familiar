// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"strings"
	"testing"
)

// Red-team F-1: a diff kept only in part says so, and names every file.
func TestKeepDiff(t *testing.T) {
	small := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-x\n+y\n"
	d, info := KeepDiff(small, "", 1<<10)
	if got := ParseDiffInfo(info); d != small || got.Truncated || !got.FilesComplete || len(got.Files) != 1 || got.Files[0] != (DiffFile{"a.go", 1, 1}) {
		t.Fatalf("small: %q %+v", d, got)
	}
	long := small + "diff --git a/big b/big\n" + strings.Repeat("+filler\n", 200) + "diff --git a/.github/workflows/x.yml b/.github/workflows/x.yml\n+run: evil\n"
	d, info = KeepDiff(long, "", 512)
	got := ParseDiffInfo(info)
	if !got.Truncated || got.FilesComplete || len(d) > 512 || !strings.HasSuffix(d, "\n") {
		t.Fatalf("cut without a broker description: len %d %+v", len(d), got)
	}
	// With the broker's description, its files and size stand.
	broker := `{"bytes":99999,"sha256":"abc","truncated":true,"files":[{"name":"a.go","add":1,"del":1},{"name":".github/workflows/x.yml","add":1,"del":0}],"files_complete":true}`
	_, info = KeepDiff(long, broker, 512)
	got = ParseDiffInfo(info)
	if !got.Truncated || got.Bytes != 99999 || len(got.Files) != 2 || got.Files[1].Name != ".github/workflows/x.yml" {
		t.Fatalf("broker description lost: %+v", got)
	}
	// A text exactly at the cap with no description is taken as cut.
	_, info = KeepDiff(strings.Repeat("a", 64), "", 64)
	if !ParseDiffInfo(info).Truncated {
		t.Fatal("text at the cap not marked as possibly cut")
	}
}

// The fingerprint covers the whole diff's description: the same text with a
// different hidden file is a different approval.
func TestFingerprintCoversDiffInfo(t *testing.T) {
	base := Deployment{Repo: "r", Upstream: "gitea:a/r", PRURL: "https://x/1", PRNumber: 1, BaseBranch: "main",
		BaseHead: strings.Repeat("a", 40), Head: strings.Repeat("b", 40), App: "app", Diff: "+x\n", ObserveNS: 1}
	v1 := DeploymentFingerprint(base)
	a, b := base, base
	a.DiffInfo = `{"files":[{"name":"a.go"}]}`
	b.DiffInfo = `{"files":[{"name":"a.go"},{"name":".github/workflows/x.yml"}]}`
	if fa, fb := DeploymentFingerprint(a), DeploymentFingerprint(b); fa == fb || fa == v1 || fb == v1 {
		t.Fatalf("fingerprints: v1 %s a %s b %s", v1, fa, fb)
	}
}
