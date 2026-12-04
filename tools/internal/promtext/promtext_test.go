// SPDX-License-Identifier: Apache-2.0

package promtext

import (
	"strings"
	"testing"
)

func TestWrite(t *testing.T) {
	r := New()
	r.Counter("x_requests_total", "Requests.")
	r.Counter("x_requests_errors_total", "Errors; shares a prefix with x_requests_total.")
	r.Gauge("x_last_seconds", "When.")
	r.Zero("x_requests_total", "decision", "refused")
	r.Inc("x_requests_total", "decision", "forwarded")
	r.Inc("x_requests_total", "decision", "forwarded")
	r.Add("x_requests_errors_total", 3)
	r.Set("x_last_seconds", 12.5)
	r.Inc("x_requests_total", "decision", `say "hi"`+"\n")
	var b strings.Builder
	r.Write(&b)
	out := b.String()
	for _, want := range []string{
		"# TYPE x_requests_total counter",
		`x_requests_total{decision="forwarded"} 2`,
		`x_requests_total{decision="refused"} 0`,
		`x_requests_total{decision="say \"hi\"\n"} 1`,
		"x_requests_errors_total 3",
		"# TYPE x_last_seconds gauge",
		"x_last_seconds 12.5",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Count(out, "x_requests_errors_total 3") != 1 {
		t.Errorf("a series was written under two names:\n%s", out)
	}
}
