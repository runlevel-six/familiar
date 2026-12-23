// SPDX-License-Identifier: Apache-2.0

package provisioner

import (
	"encoding/json"
	"testing"
)

// tmpLimit is a pod's bound on /tmp.
func tmpLimit(t *testing.T, pod any) string {
	t.Helper()
	b, _ := json.Marshal(pod)
	var p struct {
		Spec struct {
			Volumes []struct {
				Name     string
				EmptyDir struct{ SizeLimit string }
			}
		}
	}
	if err := json.Unmarshal(b, &p); err != nil {
		t.Fatal(err)
	}
	for _, v := range p.Spec.Volumes {
		if v.Name == "tmp" {
			return v.EmptyDir.SizeLimit
		}
	}
	return ""
}

// A build may write a compiled binary to /tmp (2026-12-23: one did, and its
// pod was evicted at 64Mi); a conversation has no commands to run.
func TestBuildsHaveRoomInTmp(t *testing.T) {
	if got := tmpLimit(t, Template{}.Pod("w-1", nil)); got != "64Mi" {
		t.Error("a conversation's /tmp:", got)
	}
	if got := tmpLimit(t, Template{ForgeURL: "http://forge.invalid"}.Pod("w-2", nil)); got != "1Gi" {
		t.Error("a build's /tmp:", got)
	}
}
