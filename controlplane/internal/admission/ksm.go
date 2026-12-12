// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// KSMSource reads node facts from Prometheus only (kube-state-metrics and
// node-exporter series), so the control plane needs no Kubernetes API
// permission for admission. It reproduces the scheduler's accounting per pod
// and errs high where the metrics can't say more:
//
//	effective = max(sum(containers) + sum(sidecars), max(regular init) + sum(sidecars)) + overhead
//
// The scheduler adds only the sidecars started before each regular init
// container; init order isn't in the metrics, so all sidecars are added: an
// upper bound (validated against the scheduler-rule computation from the API,
// docs/v3 progress 2026-12-12). Pods that are Pending without a node count too
// (single-node site: they will land here). Pod-level resources
// (spec.resources) aren't in the metrics; none are used on the site today, and
// the site check (cmd/admission-check) compares this computation with the
// scheduler rule over the API so a difference is found, not assumed away.
type KSMSource struct {
	PromURL string
	Node    string
	Client  *http.Client
	// UsedQuery returns the node's memory-used fraction; AgeQuery the age in
	// seconds of the sample behind it.
	UsedQuery, AgeQuery string
}

type series struct {
	labels map[string]string
	value  float64
	at     float64 // sample timestamp, unix seconds
}

func (k *KSMSource) query(ctx context.Context, q string) ([]series, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, k.PromURL+"/api/v1/query?"+url.Values{"query": {q}}.Encode(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := k.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("prometheus: status %d", resp.StatusCode)
	}
	var r struct {
		Status string `json:"status"`
		Data   struct {
			Result []struct {
				Metric map[string]string `json:"metric"`
				Value  [2]any            `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&r); err != nil || r.Status != "success" {
		return nil, fmt.Errorf("prometheus: unreadable answer")
	}
	out := make([]series, 0, len(r.Data.Result))
	for _, x := range r.Data.Result {
		ts, _ := x.Value[0].(float64)
		s, _ := x.Value[1].(string)
		v, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return nil, fmt.Errorf("prometheus: non-numeric sample %q", s)
		}
		out = append(out, series{labels: x.Metric, value: v, at: ts})
	}
	return out, nil
}

type podKey struct{ ns, pod string }

func byPod(ss []series) map[podKey]float64 {
	m := map[podKey]float64{}
	for _, s := range ss {
		m[podKey{s.labels["namespace"], s.labels["pod"]}] = s.value
	}
	return m
}

func (k *KSMSource) one(ctx context.Context, q string) (float64, error) {
	ss, err := k.query(ctx, q)
	if err != nil {
		return 0, err
	}
	if len(ss) != 1 {
		return 0, fmt.Errorf("%q returned %d series", q, len(ss))
	}
	return ss[0].value, nil
}

// Queries (exported for the site check tool and tests).
func KSMQueries(node string) map[string]string {
	n := strconv.Quote(node)
	return map[string]string{
		// Pods on this node, or Pending with no node yet; not finished.
		"pods": `max by(namespace,pod)(kube_pod_status_phase{phase=~"Running|Pending"} == 1)
			* on(namespace,pod) group_left() (max by(namespace,pod)(kube_pod_info{node=` + n + `}) or max by(namespace,pod)(kube_pod_info{node=""}))`,
		"containers": `sum by(namespace,pod)(kube_pod_container_resource_requests{resource="memory"})`,
		"sidecars": `sum by(namespace,pod)(kube_pod_init_container_resource_requests{resource="memory"}
			* on(namespace,pod,container) group_left() max by(namespace,pod,container)(kube_pod_init_container_info{restart_policy="Always"}))`,
		"inits": `max by(namespace,pod)(kube_pod_init_container_resource_requests{resource="memory"}
			unless on(namespace,pod,container) kube_pod_init_container_info{restart_policy="Always"})`,
		"overhead":    `max by(namespace,pod)(kube_pod_overhead_memory_bytes)`,
		"allocatable": `kube_node_status_allocatable{resource="memory",unit="byte",node=` + n + `}`,
		// Any adverse condition true (or Ready not true) makes the node unhealthy.
		"bad_conditions": `count(kube_node_status_condition{node=` + n + `,condition=~"MemoryPressure|DiskPressure|PIDPressure",status="true"} == 1)
			or count(kube_node_status_condition{node=` + n + `,condition="Ready",status="true"} == 0) or vector(0)`,
		"ksm_up":  `min(up{job="kube-state-metrics"})`,
		"ksm_age": `time() - min(timestamp(kube_pod_info{node=` + n + `}))`,
	}
}

func (k *KSMSource) Read(ctx context.Context) (Facts, error) {
	var f Facts
	q := KSMQueries(k.Node)
	if up, err := k.one(ctx, q["ksm_up"]); err != nil || up != 1 {
		return f, fmt.Errorf("kube-state-metrics not up (%v)", err)
	}
	pods, err := k.query(ctx, q["pods"])
	if err != nil {
		return f, err
	}
	if len(pods) == 0 {
		return f, fmt.Errorf("no pods reported for node %s: incomplete metrics", k.Node)
	}
	parts := map[string]map[podKey]float64{}
	for _, name := range []string{"containers", "sidecars", "inits", "overhead"} {
		ss, err := k.query(ctx, q[name])
		if err != nil {
			return f, err
		}
		parts[name] = byPod(ss)
	}
	var total float64
	for _, p := range pods {
		key := podKey{p.labels["namespace"], p.labels["pod"]}
		// No request series: the pod's containers set no memory request
		// (kube-state-metrics omits them). The pod list itself comes from
		// kube-state-metrics, whose liveness and freshness are checked.
		c := parts["containers"][key]
		side := parts["sidecars"][key]
		total += max(c+side, parts["inits"][key]+side) + parts["overhead"][key]
	}
	f.RequestedBytes = int64(math.Ceil(total))
	alloc, err := k.one(ctx, q["allocatable"])
	if err != nil {
		return f, err
	}
	f.AllocatableBytes = int64(alloc)
	bad, err := k.one(ctx, q["bad_conditions"])
	if err != nil {
		return f, err
	}
	f.NodeHealthy = bad == 0
	if !f.NodeHealthy {
		f.Unhealthy = "condition from kube-state-metrics"
	}
	if f.UsedFrac, err = k.one(ctx, k.UsedQuery); err != nil || f.UsedFrac > 1 {
		return f, fmt.Errorf("memory used: %v", err)
	}
	// Freshness: the older of the kube-state-metrics and memory-use samples.
	age, err := k.one(ctx, q["ksm_age"])
	if err != nil {
		return f, err
	}
	usedAge, err := k.one(ctx, k.AgeQuery)
	if err != nil {
		return f, err
	}
	f.SampleAge = time.Duration(max(age, usedAge) * float64(time.Second))
	return f, nil
}
