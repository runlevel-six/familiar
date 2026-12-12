// SPDX-License-Identifier: Apache-2.0

package policy_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/runlevel-six/familiar/controlplane/internal/policy"
	"github.com/runlevel-six/familiar/controlplane/internal/policy/pred"
)

type outcome struct {
	version string
	err     error
}

func TestLoaderFailsClosedAndAudits(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "policy.json")
	good, err := os.ReadFile("testdata/v3-policy.json")
	if err != nil {
		t.Fatal(err)
	}
	var got []outcome
	e := policy.NewEngine(pred.New(), policy.FailClosed)
	l := &policy.Loader{Path: path, Engine: e, Notify: func(v string, err error) { got = append(got, outcome{v, err}) }}

	// No file yet: rejected, nothing active, every request denied.
	if err := l.Reload(); err == nil || e.Version() != "" {
		t.Fatalf("missing file: %v %q", err, e.Version())
	}
	_ = os.WriteFile(path, good, 0o644)
	if err := l.Reload(); err != nil || !strings.HasPrefix(e.Version(), "v3-example-1@") {
		t.Fatalf("valid file: %v %q", err, e.Version())
	}
	v1 := e.Version()
	// Unchanged content: no reload, no notification.
	n := len(got)
	_ = l.Reload()
	if len(got) != n {
		t.Fatal("re-activated unchanged content")
	}
	// A tightening edit with a typo: fail closed (no older, looser policy stays).
	_ = os.WriteFile(path, []byte(strings.Replace(string(good), `"effect": "deny"`, `"effect": "denny"`, 1)), 0o644)
	if err := l.Reload(); err == nil || e.Version() != "" {
		t.Fatalf("invalid edit kept a policy active: %v %q", err, e.Version())
	}
	if d := e.Evaluate(&policy.Request{}); d.Outcome != policy.Deny || d.Reason != "no active policy" {
		t.Fatalf("%+v", d)
	}
	// Fixed: active again, same content ⇒ same version.
	_ = os.WriteFile(path, good, 0o644)
	if err := l.Reload(); err != nil || e.Version() != v1 {
		t.Fatalf("restore: %v %q", err, e.Version())
	}
	// Removed: fail closed.
	_ = os.Remove(path)
	if err := l.Reload(); !errors.Is(err, os.ErrNotExist) || e.Version() != "" {
		t.Fatalf("removed file: %v %q", err, e.Version())
	}
	// Every outcome was reported, with the version or the error.
	var rejected, activated int
	for _, o := range got {
		if o.err != nil {
			rejected++
		} else if o.version != "" {
			activated++
		}
	}
	if rejected != 3 || activated != 2 {
		t.Fatalf("notifications: %+v", got)
	}
}
