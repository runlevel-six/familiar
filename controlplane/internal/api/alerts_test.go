// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

const alertKey = "alertmanager-key-0123456789abcdef"

func alertEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	bs, err := NewBrokerSet([]Broker{
		{Name: "alertmanager", TokenSHA256: hashKey(alertKey), Actions: []string{"alerts.ingest"}},
		{Name: "model", TokenSHA256: hashKey(modelKey), Actions: []string{"model.invoke"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	e.svc.Brokers = bs
	withResponsibilities(t, e, map[string]any{"id": "alert-check", "project": "app-a", "objective": "Investigate the alert and report.",
		"context_class": "internal-private", "actions": []string{"model.invoke"}, "resources": []string{"model:*"}, "budget_usd": 0.75,
		"deadline_hours": 2, "on_alert": map[string]any{"severities": []string{"warning", "critical"}, "exclude_alertnames": []string{"Watchdog"},
			"cooldown": "6h", "per_day": 2}})
	return e
}

func alertJSON(fp, name, severity, ns, status string) string {
	return fmt.Sprintf(`{"status":%q,"labels":{"alertname":%q,"severity":%q,"namespace":%q,"secret_label":"s3cr3t"},
	  "annotations":{"summary":"%s is unhappy\u0007","note":"dropped"},"startsAt":"2026-12-13T10:00:00Z","endsAt":"0001-01-01T00:00:00Z",
	  "fingerprint":%q}`, status, name, severity, ns, name, fp)
}

func (e *env) postAlerts(key string, alerts ...string) (int, map[string]any) {
	return e.do(e.svc.BrokerHandler(), req{"POST", "/b/alerts", `{"version":"4","status":"firing","receiver":"familiar","alerts":[` + strings.Join(alerts, ",") + `]}`,
		map[string]string{"Authorization": "Bearer " + key}})
}

// M4.1 / T-27: Alertmanager's alerts are authenticated, projected and
// stored; a matching firing alert starts one report-only run with the alert
// as untrusted evidence; duplicates, alerts about familiar itself and other
// severities start nothing; cooldown and the daily cap hold.
func TestAlertIntake(t *testing.T) {
	e := alertEnv(t)
	ctx := context.Background()
	if c, _ := e.postAlerts("nope", alertJSON("aaaa1111", "CephHealthWarning", "warning", "rook-ceph", "firing")); c != 401 {
		t.Fatal("unknown broker:", c)
	}
	if c, _ := e.postAlerts(modelKey, alertJSON("aaaa1111", "CephHealthWarning", "warning", "rook-ceph", "firing")); c != 403 {
		t.Fatal("a broker without alerts.ingest:", c)
	}
	c, b := e.postAlerts(alertKey,
		alertJSON("aaaa1111", "CephHealthWarning", "warning", "rook-ceph", "firing"),
		alertJSON("bbbb2222", "Watchdog", "none", "monitoring", "firing"),
		alertJSON("cccc3333", "FamiliarControlDown", "critical", "familiar-v3", "firing"),
		alertJSON("dddd4444", "SomethingInfo", "info", "monitoring", "firing"),
		alertJSON("not-a-fp", "Forged", "critical", "x", "firing"))
	if c != 200 || b["stored"] != 4.0 {
		t.Fatalf("ingest: %d %v", c, b)
	}
	e.svc.RunAlertResponsibilities(ctx)
	runs := e.runsOf(t, "alert-check")
	if len(runs) != 1 || !strings.HasPrefix(runs[0].ID, "alert-check-cephhealthwarning-") {
		t.Fatalf("runs: %+v", runs)
	}
	run := runs[0].ID
	_, h := e.do(e.owner, req{"GET", "/api/assignments/" + run + "/history", "", e.ownerHdr()})
	hist := mustJSON(h)
	if !strings.Contains(hist, `"kind":"evidence"`) || !strings.Contains(hist, "Untrusted evidence") || !strings.Contains(hist, "CephHealthWarning") {
		t.Fatalf("evidence: %s", hist)
	}
	if strings.Contains(hist, "s3cr3t") || strings.Contains(hist, "dropped") || strings.Contains(hist, `\u0007`) {
		t.Fatalf("unprojected or unclean content reached the run: %s", hist)
	}
	_, al := e.do(e.owner, req{"GET", "/api/alerts", "", e.ownerHdr()})
	outcomes := mustJSON(al)
	for _, want := range []string{"about familiar itself", "no alert responsibility matches", "investigation started"} {
		if !strings.Contains(outcomes, want) {
			t.Errorf("outcomes lack %q: %s", want, outcomes)
		}
	}
	if strings.Contains(outcomes, "Forged") || strings.Contains(outcomes, "s3cr3t") {
		t.Fatalf("stored what it shouldn't: %s", outcomes)
	}

	// Re-fired while the run is live: waits, starts nothing.
	e.postAlerts(alertKey, alertJSON("aaaa1111", "CephHealthWarning", "warning", "rook-ceph", "firing"))
	e.svc.RunAlertResponsibilities(ctx)
	if n := len(e.runsOf(t, "alert-check")); n != 1 {
		t.Fatalf("a live run was doubled: %d", n)
	}
	// Ended, re-fired within the cooldown: still nothing.
	e.do(e.owner, req{"POST", "/api/assignments/" + run + "/cancel", "{}", e.ownerHdr()})
	e.svc.RunAlertResponsibilities(ctx)
	if n := len(e.runsOf(t, "alert-check")); n != 1 {
		t.Fatalf("within the cooldown: %d runs", n)
	}
	// After the cooldown: a second run.
	e.clk = e.clk.Add(7 * time.Hour)
	e.postAlerts(alertKey, alertJSON("aaaa1111", "CephHealthWarning", "warning", "rook-ceph", "firing"))
	e.svc.RunAlertResponsibilities(ctx)
	runs = e.runsOf(t, "alert-check")
	if len(runs) != 2 {
		t.Fatalf("after the cooldown: %+v", runs)
	}
	// A new alert: the daily cap (2) holds.
	e.do(e.owner, req{"POST", "/api/assignments/" + runs[0].ID + "/cancel", "{}", e.ownerHdr()})
	e.clk = e.clk.Add(time.Minute)
	e.postAlerts(alertKey, alertJSON("eeee5555", "NodeDiskFilling", "critical", "kube-system", "firing"))
	e.svc.RunAlertResponsibilities(ctx)
	if n := len(e.runsOf(t, "alert-check")); n != 2 {
		t.Fatalf("daily cap: %d runs", n)
	}
	if _, al := e.do(e.owner, req{"GET", "/api/alerts", "", e.ownerHdr()}); !strings.Contains(mustJSON(al), "cap 2") {
		t.Fatalf("cap outcome: %s", mustJSON(al))
	}
	// The owner can't "run now" an alert responsibility.
	if c, _ := e.do(e.owner, req{"POST", "/api/responsibilities/alert-check/run", "{}", e.ownerHdr()}); c != 409 {
		t.Fatal("run now on an alert responsibility:", c)
	}
	if c, b := e.do(e.owner, req{"GET", "/api/responsibilities", "", e.ownerHdr()}); c != 200 || !strings.Contains(mustJSON(b), `"on_alert"`) {
		t.Fatalf("listing: %d %v", c, b)
	}
}

// An alert-triggered responsibility is checked like any other: exactly one
// of every and on_alert, bounded cooldown and cap.
func TestAlertResponsibilityValidation(t *testing.T) {
	e := newEnv(t)
	base := func(on map[string]any, extra ...any) map[string]any {
		r := map[string]any{"id": "alert-check", "project": "app-a", "objective": "x", "context_class": "internal-private",
			"actions": []string{"model.invoke"}, "resources": []string{"model:*"}, "budget_usd": 0.75, "deadline_hours": 2, "on_alert": on}
		for i := 0; i+1 < len(extra); i += 2 {
			r[extra[i].(string)] = extra[i+1]
		}
		return r
	}
	good := map[string]any{"severities": []string{"warning"}, "cooldown": "6h", "per_day": 6}
	if err := e.svc.Policy.Load(policyWith(t, base(good))); err != nil {
		t.Fatal("valid:", err)
	}
	for name, r := range map[string]map[string]any{
		"every too":     base(good, "every", "24h"),
		"no severities": base(map[string]any{"severities": []string{}, "cooldown": "6h", "per_day": 6}),
		"cooldown 1m":   base(map[string]any{"severities": []string{"warning"}, "cooldown": "1m", "per_day": 6}),
		"per_day 0":     base(map[string]any{"severities": []string{"warning"}, "cooldown": "6h", "per_day": 0}),
		"deadline 48h":  base(good, "deadline_hours", 48),
		"long id":       base(good, "id", "a-very-long-alert-responsibility-id"),
	} {
		if err := e.svc.Policy.Load(policyWith(t, r)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
