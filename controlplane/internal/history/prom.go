// SPDX-License-Identifier: Apache-2.0

package history

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/inventory"
	"github.com/runlevel-six/familiar/controlplane/internal/rightsize"
)

// Prom is a read-only Prometheus range source (the control plane's existing
// metrics path; no Kubernetes API permission).
type Prom struct {
	URL    string
	Client *http.Client
	// MaxBytes bounds one answer (default 64 MiB).
	MaxBytes int64
}

func (p *Prom) Range(ctx context.Context, query string, start, end time.Time, step time.Duration) ([]Series, error) {
	v := url.Values{"query": {query}, "start": {strconv.FormatInt(start.Unix(), 10)}, "end": {strconv.FormatInt(end.Unix(), 10)},
		"step": {strconv.Itoa(int(step.Seconds()))}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.URL+"/api/v1/query_range?"+v.Encode(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := p.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("prometheus: status %d", resp.StatusCode)
	}
	limit := p.MaxBytes
	if limit == 0 {
		limit = 64 << 20
	}
	var r struct {
		Status string `json:"status"`
		Data   struct {
			ResultType string `json:"resultType"`
			Result     []struct {
				Metric map[string]string `json:"metric"`
				Values [][2]any          `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	lr := &io.LimitedReader{R: resp.Body, N: limit + 1}
	if err := json.NewDecoder(lr).Decode(&r); err != nil || r.Status != "success" || r.Data.ResultType != "matrix" {
		if lr.N <= 0 {
			return nil, fmt.Errorf("prometheus: answer over %d bytes", limit)
		}
		return nil, fmt.Errorf("prometheus: unreadable answer")
	}
	out := make([]Series, 0, len(r.Data.Result))
	for _, s := range r.Data.Result {
		se := Series{Labels: s.Metric}
		for _, pv := range s.Values {
			ts, ok1 := pv[0].(float64)
			str, ok2 := pv[1].(string)
			if !ok1 || !ok2 {
				continue
			}
			f, err := strconv.ParseFloat(str, 64)
			if err != nil || math.IsInf(f, 0) || math.IsNaN(f) { // NaN: e.g. a 0/0 ratio in an idle step; missing, not a value
				continue
			}
			se.Samples = append(se.Samples, rightsize.Sample{T: time.Unix(0, int64(ts*1e9)).UTC(), V: f})
		}
		out = append(out, se)
	}
	return out, nil
}

// Ownership queries (kube-state-metrics): pods to their controllers, and
// ReplicaSets to their Deployments, over the day.
const (
	podOwnerQuery = `max by (namespace, pod, owner_kind, owner_name) (kube_pod_owner)`
	rsOwnerQuery  = `max by (namespace, replicaset, owner_kind, owner_name) (kube_replicaset_owner)`
)

// Owners builds the day's resolver from ownership records, so identities
// are stable workloads (the inventory's ids), never pods:
//   - a Deployment's pods (through their ReplicaSet): revision = the ReplicaSet;
//   - StatefulSet, DaemonSet: one revision ("");
//   - static pods (owned by a Node): the pod is the workload;
//   - Jobs and unowned pods are skipped (short-lived batch work, E-07).
//
// q runs a range query within the collector's budget.
func Owners(ctx context.Context, q func(query string) ([]Series, error)) (Resolver, error) {
	rs, err := q(rsOwnerQuery)
	if err != nil {
		return nil, err
	}
	deployOf := map[string]string{} // ns/replicaset -> deployment
	for _, s := range rs {
		l := s.Labels
		if l["owner_kind"] == "Deployment" {
			deployOf[l["namespace"]+"/"+l["replicaset"]] = l["owner_name"]
		}
	}
	pods, err := q(podOwnerQuery)
	if err != nil {
		return nil, err
	}
	type own struct{ workload, revision string }
	owner := map[string]own{}
	for _, s := range pods {
		l := s.Labels
		ns, pod, kind, name := l["namespace"], l["pod"], l["owner_kind"], l["owner_name"]
		switch kind {
		case "ReplicaSet":
			if d := deployOf[ns+"/"+name]; d != "" {
				owner[ns+"/"+pod] = own{inventory.WorkloadID(ns, "Deployment", d), name}
			}
		case "StatefulSet", "DaemonSet":
			owner[ns+"/"+pod] = own{inventory.WorkloadID(ns, kind, name), ""}
		case "Node":
			owner[ns+"/"+pod] = own{inventory.WorkloadID(ns, "StaticPod", pod), ""}
		}
	}
	return func(l map[string]string) (Identity, bool) {
		c := l["container"]
		if c == "" || c == "POD" || strings.ContainsAny(c, "\x00") {
			return Identity{}, false
		}
		o, ok := owner[l["namespace"]+"/"+l["pod"]]
		if !ok {
			return Identity{}, false
		}
		return Identity{Workload: o.workload, Container: c, Revision: o.revision}, true
	}, nil
}
