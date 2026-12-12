// SPDX-License-Identifier: Apache-2.0

// e07report turns fetch.py's output into workloads and runs the right-sizing
// method over them, printing a Markdown report. Read-only; proposes nothing
// that is applied. Output contains site data: private record only.
//
//	e07report -data fetch.json -overhead overhead.json -protected-ns 'familiar-.*' -high-ns 'kube-system|rook-ceph|monitoring'
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/runlevel-six/familiar/spikes/e07-rightsizing/rightsize"
)

type promSeries struct {
	Metric map[string]string `json:"metric"`
	Values [][2]any          `json:"values"`
	Value  [2]any            `json:"value"`
}

type fetched struct {
	Start, End, Step, Days int64
	Series                 []promSeries `json:"series"`
	PodLevel               []promSeries `json:"pod_level"`
	Requests               []promSeries `json:"requests"`
	Limits                 []promSeries `json:"limits"`
	Owners                 []promSeries `json:"owners"`
	RSOwners               []promSeries `json:"rs_owners"`
	Restarts               []promSeries `json:"restarts"`
	OOM                    []promSeries `json:"oom"`
	QoS                    []promSeries `json:"qos"`
	Runtime                []promSeries `json:"runtime"`
}

func num(v any) float64 {
	switch x := v.(type) {
	case string:
		f, _ := strconv.ParseFloat(x, 64)
		return f
	case float64:
		return x
	}
	return 0
}

func samples(s promSeries) []rightsize.Sample {
	out := make([]rightsize.Sample, 0, len(s.Values))
	for _, v := range s.Values {
		out = append(out, rightsize.Sample{T: time.Unix(int64(num(v[0])), 0).UTC(), V: num(v[1])})
	}
	return out
}

func parseQty(q string) float64 {
	units := map[string]float64{"Ki": 1 << 10, "Mi": 1 << 20, "Gi": 1 << 30, "K": 1e3, "M": 1e6, "G": 1e9}
	for u, m := range units {
		if strings.HasSuffix(q, u) {
			v, _ := strconv.ParseFloat(strings.TrimSuffix(q, u), 64)
			return v * m
		}
	}
	v, _ := strconv.ParseFloat(q, 64)
	return v
}

func main() {
	dataPath := flag.String("data", "", "fetch.py output")
	ovPath := flag.String("overhead", "", "ns/pod → overhead quantity (JSON)")
	protected := flag.String("protected-ns", "^familiar-", "namespaces excluded (regexp)")
	high := flag.String("high-ns", "^(kube-system|rook-ceph|monitoring|argocd)$", "namespaces proposal-only as high criticality (regexp)")
	flag.Parse()
	var d fetched
	b, err := os.ReadFile(*dataPath)
	if err != nil {
		panic(err)
	}
	if err := json.Unmarshal(b, &d); err != nil {
		panic(err)
	}
	overhead := map[string]string{}
	if *ovPath != "" {
		ob, _ := os.ReadFile(*ovPath)
		_ = json.Unmarshal(ob, &overhead)
	}
	protRe, highRe := regexp.MustCompile(*protected), regexp.MustCompile(*high)

	// Ownership: pod → workload (ReplicaSet → Deployment).
	rsOwner := map[string]string{}
	for _, s := range d.RSOwners {
		m := s.Metric
		if m["owner_kind"] != "" && m["owner_kind"] != "<none>" {
			rsOwner[m["namespace"]+"/"+m["replicaset"]] = strings.ToLower(m["owner_kind"]) + ":" + m["owner_name"]
		}
	}
	podWorkload := map[string]string{}
	skippedJobs := map[string]bool{}
	for _, s := range d.Owners {
		m := s.Metric
		key := m["namespace"] + "/" + m["pod"]
		switch m["owner_kind"] {
		case "ReplicaSet":
			if o, ok := rsOwner[m["namespace"]+"/"+m["owner_name"]]; ok {
				podWorkload[key] = m["namespace"] + "/" + o
			} else {
				podWorkload[key] = m["namespace"] + "/replicaset:" + m["owner_name"]
			}
		case "Job":
			skippedJobs[key] = true
		case "StatefulSet", "DaemonSet":
			podWorkload[key] = m["namespace"] + "/" + strings.ToLower(m["owner_kind"]) + ":" + m["owner_name"]
		default: // static or bare pods: the pod is the workload
			podWorkload[key] = m["namespace"] + "/pod:" + m["pod"]
		}
	}
	wlOf := func(ns, pod string) (string, bool) {
		k := ns + "/" + pod
		if skippedJobs[k] {
			return "", false
		}
		if w, ok := podWorkload[k]; ok {
			return w, true
		}
		return ns + "/unowned:" + pod, true
	}

	type agg struct {
		w           rightsize.Workload
		currentPods map[string]bool
	}
	wls := map[string]*agg{}
	get := func(id, ns string) *agg {
		a, ok := wls[id]
		if !ok {
			a = &agg{w: rightsize.Workload{ID: id, Namespace: ns}, currentPods: map[string]bool{}}
			wls[id] = a
		}
		return a
	}
	containerPods := map[string]bool{} // pods with container-level series
	jobsSkipped := 0
	for _, s := range d.Series {
		m := s.Metric
		w, ok := wlOf(m["namespace"], m["pod"])
		if !ok {
			jobsSkipped++
			continue
		}
		containerPods[m["namespace"]+"/"+m["pod"]] = true
		a := get(w+"/"+m["container"], m["namespace"])
		a.w.Pods = append(a.w.Pods, rightsize.PodSeries{Pod: m["pod"], Samples: samples(s)})
	}
	vmPods := map[string]bool{}
	for _, s := range d.Runtime {
		if strings.HasPrefix(s.Metric["runtimeclass_name"], "kata") {
			vmPods[s.Metric["namespace"]+"/"+s.Metric["pod"]] = true
		}
	}
	kataPods, shortLived := 0, 0
	for _, s := range d.PodLevel {
		m := s.Metric
		if m["image"] != "" { // the pause container, not the pod cgroup
			continue
		}
		k := m["namespace"] + "/" + m["pod"]
		if containerPods[k] {
			continue
		}
		if !vmPods[k] {
			// Not a VM pod, yet no container series: a pod gone before its
			// containers were scraped (short-lived batch). Not right-sizable here.
			shortLived++
			continue
		}
		w, ok := wlOf(m["namespace"], m["pod"])
		if !ok {
			jobsSkipped++
			continue
		}
		kataPods++
		a := get(w+"/(pod)", m["namespace"])
		a.w.PodLevel = true
		a.w.Pods = append(a.w.Pods, rightsize.PodSeries{Pod: m["pod"], Samples: samples(s)})
	}
	// Current requests and limits (what a change would edit), from pods that exist now.
	for _, kind := range []struct {
		list []promSeries
		lim  bool
	}{{d.Requests, false}, {d.Limits, true}} {
		for _, s := range kind.list {
			m := s.Metric
			w, ok := wlOf(m["namespace"], m["pod"])
			if !ok {
				continue
			}
			id := w + "/" + m["container"]
			if _, ok := wls[id]; !ok {
				id = w + "/(pod)"
			}
			a, ok := wls[id]
			if !ok {
				continue
			}
			v := num(s.Value[1])
			podKey := m["namespace"] + "/" + m["pod"]
			if kind.lim {
				a.w.LimitBytes = max(a.w.LimitBytes, v)
				continue
			}
			if a.w.PodLevel {
				if !a.currentPods[podKey+"/"+m["container"]] {
					a.currentPods[podKey+"/"+m["container"]] = true
					a.w.RequestBytes += v // pod-level: sum of containers (one current pod assumed)
				}
			} else {
				a.w.RequestBytes = max(a.w.RequestBytes, v)
			}
			if o, ok := overhead[podKey]; ok && a.w.PodLevel {
				a.w.OverheadBytes = parseQty(o)
			}
		}
	}
	for _, s := range d.Restarts {
		m := s.Metric
		if w, ok := wlOf(m["namespace"], m["pod"]); ok {
			if a, ok := wls[w+"/"+m["container"]]; ok {
				a.w.Restarts += int(num(s.Value[1]) + 0.5)
			}
		}
	}
	for _, s := range d.OOM {
		m := s.Metric
		if w, ok := wlOf(m["namespace"], m["pod"]); ok {
			if a, ok := wls[w+"/"+m["container"]]; ok {
				a.w.OOMKills++
			}
		}
	}
	for _, s := range d.QoS {
		m := s.Metric
		if m["qos_class"] != "guaranteed" {
			continue
		}
		if w, ok := wlOf(m["namespace"], m["pod"]); ok {
			for id, a := range wls {
				if strings.HasPrefix(id, w+"/") {
					a.w.Guaranteed = true
				}
			}
		}
	}

	from, to := time.Unix(d.Start, 0).UTC(), time.Unix(d.End, 0).UTC()
	p := rightsize.Policy{Window: to.Sub(from), Step: time.Duration(d.Step) * time.Second, MinWindow: 7 * 24 * time.Hour,
		MinCoverage: 0.9, Margin: 0.2, PeakMargin: 0.1, FloorBytes: 32 << 20, MaxStepDown: 0.3, MinChange: 0.15,
		ProposalOnly: []string{"high", "unendorsed"}, Exclude: []string{"protected"}, RoundToBytes: 16 << 20, MinSamples: 500}

	var recs []rightsize.Recommendation
	var ws []rightsize.Workload
	noRequest := 0
	for _, a := range wls {
		w := a.w
		switch {
		case protRe.MatchString(w.Namespace):
			w.Criticality = "protected"
		case highRe.MatchString(w.Namespace):
			w.Criticality = "high"
		default:
			w.Criticality = "unendorsed"
		}
		if w.RequestBytes == 0 {
			noRequest++ // gone workloads, or no memory request (can't right-size a request that isn't there)
			continue
		}
		recs = append(recs, rightsize.Recommend(w, p, from, to))
		ws = append(ws, w)
	}
	sort.Slice(recs, func(i, j int) bool { return recs[i].SchedulingDelta > recs[j].SchedulingDelta })
	ag := rightsize.AggregateOf(ws, recs, p, from, to)

	count := map[rightsize.Action]int{}
	for _, r := range recs {
		count[r.Action]++
	}
	mi := func(v float64) string { return fmt.Sprintf("%.0f", v/(1<<20)) }
	fmt.Printf("# E-07 method run (read-only), %s → %s\n\n", from.Format(time.RFC3339), to.Format(time.RFC3339))
	fmt.Printf("Policy (illustrative, NOT owner-endorsed): margin %.0f%% over P99, at least max+%.0f%%, floor 32Mi, step ≤ %.0f%%, min change %.0f%%, min history 7d, min coverage 90%%. All results proposal-only; nothing applied.\n\n",
		p.Margin*100, p.PeakMargin*100, p.MaxStepDown*100, p.MinChange*100)
	fmt.Printf("- Workload-containers analysed: %d (plus %d without a current memory request or no longer present)\n", len(recs), noRequest)
	fmt.Printf("- Job/CronJob pod series skipped (batch, sized separately): %d\n", jobsSkipped)
	fmt.Printf("- Kata pods (usage only at pod level, incl. VM overhead): %d series; short-lived non-VM pods with no container series skipped: %d\n", kataPods, shortLived)
	fmt.Printf("- Actions: %v\n", count)
	fmt.Printf("- Scheduling requests freed by decreases − increases: %s Mi across %d workloads\n", mi(ag.SchedulingFreedBytes), ag.Workloads)
	fmt.Printf("- Changed workloads: sum of individual peaks %s Mi; simultaneous peak %s Mi at %s; sum of proposed requests %s Mi; simultaneous peak above proposed: %v\n\n",
		mi(ag.SumOfPeaksBytes), mi(ag.CorrelatedPeakBytes), ag.PeakAt.Format(time.RFC3339), mi(ag.SumProposedBytes), ag.PeakExceedsProposed)
	fmt.Println("| Workload | Action | Current Mi | Proposed Mi | Δ sched Mi | P50 | P99 | Max | Cov | Pods | Review | Notes |")
	fmt.Println("|---|---|---|---|---|---|---|---|---|---|---|---|")
	for _, r := range recs {
		fmt.Printf("| %s | %s | %s | %s | %s | %s | %s | %s | %.0f%% | %d | %v | %s |\n", r.Workload, r.Action, mi(r.CurrentBytes),
			mi(r.ProposedBytes), mi(r.SchedulingDelta), mi(r.Stats.P50), mi(r.Stats.P99), mi(r.Stats.Max), r.Stats.Coverage*100,
			r.Stats.Pods, r.OwnerReview, strings.ReplaceAll(strings.Join(r.Reasons, "; "), "|", "/"))
	}
}
