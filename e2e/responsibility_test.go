// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// M2.1: a responsibility in the policy file makes the real control plane
// create one run for the current period, which the provisioner starts like
// any assignment; a restart in the same period doesn't create another.
func TestResponsibilitySchedule(t *testing.T) {
	s := newStack(t)
	// An hourly responsibility whose period began a minute ago.
	now := time.Now().UTC()
	offset := time.Duration((now.Minute()+59)%60) * time.Minute
	p := filepath.Join(s.dir, "policy.json")
	doc, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	r := fmt.Sprintf(`"responsibilities":[{"id":"hourly-check","project":"e2e","objective":"Summarize the model price list.",
	 "context_class":"internal-private","every":"1h","offset":%q,"actions":["model.invoke"],"resources":["model:*"],"budget_usd":0.5,"deadline_hours":1}],`, offset.String())
	if err := os.WriteFile(p, []byte(strings.Replace(string(doc), `"conditions":{}`, r+`"conditions":{}`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	s.cp.stop()
	s.restartCP(t)

	start := now.Truncate(time.Hour).Add(offset)
	if start.After(now) {
		start = start.Add(-time.Hour)
	}
	id := "hourly-check-" + start.Format("20060102-1504")
	worker, _ := s.cluster.tokens(t, id) // admitted and provisioned
	if worker == "" {
		t.Fatal("no worker token")
	}
	runs := func() []any {
		c, b := s.ownerDo("GET", "/api/responsibilities", "")
		if c != 200 {
			t.Fatalf("list: %d %v", c, b)
		}
		rs := b["responsibilities"].([]any)
		if len(rs) != 1 {
			t.Fatalf("responsibilities: %v", rs)
		}
		return rs[0].(map[string]any)["runs"].([]any)
	}
	if rs := runs(); len(rs) != 1 || rs[0].(map[string]any)["id"] != id {
		t.Fatalf("runs: %v", rs)
	}
	s.cp.stop()
	s.restartCP(t)
	time.Sleep(time.Second) // several scheduler passes (-tick 200ms)
	if rs := runs(); len(rs) != 1 {
		t.Fatalf("a restart in the same period created another run: %v", rs)
	}
	if c, b := s.ownerDo("POST", "/api/responsibilities/hourly-check/run", "{}"); c != 409 {
		t.Fatalf("owner run beside a live one: %d %v", c, b)
	}
	// The run finishes: read-only, so it completes (nothing to verify), and
	// the responsibility can run again. Found in the cluster: a run left in
	// verifying blocked every later one.
	r2, err := http.DefaultClient.Do(req("POST", s.workerURL+"/w/finish", `{"code":"done"}`,
		map[string]string{"Authorization": "Bearer " + worker, "Content-Type": "application/json"}))
	if err != nil {
		t.Fatal(err)
	}
	r2.Body.Close()
	if c, b := s.ownerDo("GET", "/api/assignments/"+id, ""); c != 200 || b["assignment"].(map[string]any)["State"] != "completed" {
		t.Fatalf("finished run: %d %v", c, b)
	}
	if c, b := s.ownerDo("POST", "/api/responsibilities/hourly-check/run", "{}"); c != 201 {
		t.Fatalf("the next run after a completed one: %d %v", c, b)
	}
}
