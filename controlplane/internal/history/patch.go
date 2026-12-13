// SPDX-License-Identifier: Apache-2.0

package history

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/runlevel-six/familiar/controlplane/internal/rightsize"
)

// Patch is one proposal as a reviewable, exact change (M2.5): a strategic
// merge patch of a container's memory request, rendered by code from the
// deterministic report (never written by the model), for the owner to apply
// through GitOps. Nothing here applies it, and the limit is never changed:
// a limit below the new request is flagged for separate review (ADR-0006).
type Patch struct {
	Workload  string   `json:"workload"`
	Container string   `json:"container"`
	Action    string   `json:"action"`
	Request   string   `json:"request"`           // the proposed memory request, in Mi
	Current   string   `json:"current,omitempty"` // as the live object has it, when the inventory knows
	Limit     string   `json:"limit,omitempty"`
	App       string   `json:"app,omitempty"` // the Argo CD application that deploys it, when known
	Repo      string   `json:"repo,omitempty"`
	Path      string   `json:"path,omitempty"`
	Notes     []string `json:"notes,omitempty"`
	YAML      string   `json:"yaml"`
}

// Live is what the inventory knows about the container and its source.
type Live struct {
	Found           bool   // the inventory lists the container in the pod template's containers
	Request, Limit  string // memory, as the manifest has them ("" = unset)
	App, Repo, Path string
}

// patchable maps a workload kind to its API group/version and the path of
// its pod template.
var patchable = map[string]struct{ apiVersion, template string }{
	"Deployment":  {"apps/v1", "spec.template"},
	"StatefulSet": {"apps/v1", "spec.template"},
	"DaemonSet":   {"apps/v1", "spec.template"},
	"CronJob":     {"batch/v1", "spec.jobTemplate.spec.template"},
}

// RenderPatch renders p as a patch. Only increases and decreases with a
// proposed request render; static pods (node manifests) and other kinds
// have no GitOps object to patch and are refused with a reason.
func RenderPatch(p Proposal, live Live) (Patch, error) {
	if p.Action != rightsize.Increase && p.Action != rightsize.Decrease {
		return Patch{}, fmt.Errorf("%s/%s: %s is not a change", p.Workload, p.Container, p.Action)
	}
	if p.ProposedBytes <= 0 {
		return Patch{}, fmt.Errorf("%s/%s: no proposed request", p.Workload, p.Container)
	}
	parts := strings.Split(p.Workload, "/") // workload/<ns>/<Kind>/<name>
	if len(parts) != 4 || parts[0] != "workload" {
		return Patch{}, fmt.Errorf("%s: not a workload id", p.Workload)
	}
	ns, kind, name := parts[1], parts[2], parts[3]
	k, ok := patchable[kind]
	if !ok {
		return Patch{}, fmt.Errorf("%s: a %s has no GitOps object to patch (change it on the node or by hand)", p.Workload, kind)
	}
	if !safeName(ns) || !safeName(name) || !safeName(p.Container) {
		return Patch{}, fmt.Errorf("%s/%s: unexpected characters in a name", p.Workload, p.Container)
	}
	if !live.Found {
		// Strategic merge would add an unknown name as a new, imageless
		// container: init containers and native sidecars aren't patched here.
		return Patch{}, fmt.Errorf("%s/%s: the inventory doesn't list this container in the pod template's containers (an init container or sidecar, or no collection yet): change it by hand", p.Workload, p.Container)
	}
	// The history ends at midnight: the live request may have changed since.
	var changed string
	if lr, ok := ParseMemory(live.Request); ok {
		if p.Action == rightsize.Decrease && lr <= p.ProposedBytes || p.Action == rightsize.Increase && lr >= p.ProposedBytes {
			return Patch{}, fmt.Errorf("%s/%s: the live request %s already contradicts this %s (the request changed after the history window): re-evaluate next run",
				p.Workload, p.Container, live.Request, p.Action)
		}
		if p.CurrentBytes > 0 && math.Abs(lr-p.CurrentBytes) > 0.05*p.CurrentBytes {
			changed = fmt.Sprintf("the live request %s differs from the history's %s (changed after the window, or pod overhead): re-check the step", live.Request, mib(p.CurrentBytes))
		}
	}
	req := mib(p.ProposedBytes)
	out := Patch{Workload: p.Workload, Container: p.Container, Action: string(p.Action), Request: req,
		Current: live.Request, Limit: live.Limit, App: live.App, Repo: live.Repo, Path: live.Path}
	if changed != "" {
		out.Notes = append(out.Notes, changed)
	}
	if p.OwnerReview {
		out.Notes = append(out.Notes, "proposal-only: the owner reviews this change on its own")
	}
	if p.QoSChange {
		out.Notes = append(out.Notes, "QoS changes from Guaranteed to Burstable (the request drops below the limit)")
	}
	if lim, ok := ParseMemory(live.Limit); ok && lim < p.ProposedBytes {
		out.Notes = append(out.Notes, fmt.Sprintf("the limit %s is below the proposed request: review the limit with this change (not included)", live.Limit))
	} else if p.LimitReview {
		out.Notes = append(out.Notes, "the limit needs review with this change (not included)")
	}
	if live.App == "" {
		out.Notes = append(out.Notes, "no Argo CD application is known to deploy it: find its source before applying")
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# %s %s/%s container %s: memory request %s -> %s\n", strings.ToLower(kind), ns, name, p.Container, orUnset(live.Request), req)
	if live.Repo != "" {
		fmt.Fprintf(&b, "# source: %s path %s (Argo CD application %s)\n", live.Repo, orUnset(live.Path), live.App)
	}
	fmt.Fprintf(&b, "apiVersion: %s\nkind: %s\nmetadata:\n  name: %s\n  namespace: %s\n", k.apiVersion, kind, name, ns)
	indent := ""
	for _, f := range strings.Split(k.template, ".") {
		fmt.Fprintf(&b, "%s%s:\n", indent, f)
		indent += "  "
	}
	fmt.Fprintf(&b, "%sspec:\n%s  containers:\n%s    - name: %s\n%s      resources:\n%s        requests:\n%s          memory: %s\n",
		indent, indent, indent, p.Container, indent, indent, indent, req)
	out.YAML = b.String()
	return out, nil
}

// mib rounds up to a whole Mi: never below the evidence.
func mib(bytes float64) string { return strconv.FormatInt(int64(math.Ceil(bytes/(1<<20))), 10) + "Mi" }

func orUnset(s string) string {
	if s == "" {
		return "(unset)"
	}
	return s
}

// safeName: Kubernetes names (DNS labels and subdomains); anything else
// would need quoting in YAML and isn't a name the cluster accepts.
func safeName(s string) bool {
	if s == "" || len(s) > 253 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '.') {
			return false
		}
	}
	return true
}

// ParseMemory reads a Kubernetes memory quantity ("512Mi", "1G", "1e9",
// "134217728"); false for anything it can't read.
func ParseMemory(q string) (float64, bool) {
	q = strings.TrimSpace(q)
	if q == "" {
		return 0, false
	}
	mult := 1.0
	for _, u := range []struct {
		s string
		m float64
	}{{"Ki", 1 << 10}, {"Mi", 1 << 20}, {"Gi", 1 << 30}, {"Ti", 1 << 40}, {"k", 1e3}, {"M", 1e6}, {"G", 1e9}, {"T", 1e12}} {
		if strings.HasSuffix(q, u.s) {
			q, mult = strings.TrimSuffix(q, u.s), u.m
			break
		}
	}
	v, err := strconv.ParseFloat(q, 64)
	if err != nil || v < 0 || math.IsInf(v, 0) || math.IsNaN(v) {
		return 0, false
	}
	return v * mult, true
}
