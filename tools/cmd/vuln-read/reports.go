// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Getter is the subset of kube.Client used here.
type Getter interface {
	Get(ctx context.Context, path string, out any) error
}

// familiar's own namespaces are invisible to the agent (design §3 T3), as
// in cluster-read: refused as a parameter, and their reports dropped before
// anything is kept.
const hiddenNamespacePrefix = "familiar-"

func hiddenNamespace(ns string) bool { return strings.HasPrefix(ns, hiddenNamespacePrefix) }

const (
	reportsPath = "/apis/aquasecurity.github.io/v1alpha1/vulnerabilityreports"
	podsPath    = "/api/v1/pods"
)

// pageSize keeps each API response small: one report can approach 1 MB.
const pageSize = 5

// Report fields as the Trivy Operator writes them. Only what the tools
// return is decoded; title, description and links never are.
type rawReport struct {
	Metadata struct {
		Namespace string            `json:"namespace"`
		Labels    map[string]string `json:"labels"`
	} `json:"metadata"`
	Report struct {
		UpdateTimestamp time.Time `json:"updateTimestamp"`
		Artifact        struct {
			Repository string `json:"repository"`
			Tag        string `json:"tag"`
			Digest     string `json:"digest"`
		} `json:"artifact"`
		OS struct {
			Family string `json:"family"`
			Name   string `json:"name"`
		} `json:"os"`
		Vulnerabilities []struct {
			ID        string   `json:"vulnerabilityID"`
			Severity  string   `json:"severity"`
			Score     *float64 `json:"score"`
			Resource  string   `json:"resource"`
			Installed string   `json:"installedVersion"`
			Fixed     string   `json:"fixedVersion"`
			Published string   `json:"publishedDate"`
		} `json:"vulnerabilities"`
	} `json:"report"`
}

type list struct {
	Metadata struct {
		Continue string `json:"continue"`
	} `json:"metadata"`
	Items []rawReport `json:"items"`
}

// vuln is one finding, validated. severity is the effective severity
// (effectiveSeverity); vendorSeverity is what the scanner reported.
type vuln struct {
	ID             string   `json:"id"`
	Severity       string   `json:"severity"`
	VendorSeverity string   `json:"vendor_severity"`
	CVSS           *float64 `json:"cvss,omitempty"`
	Package        string   `json:"package"`
	Installed      string   `json:"installed"`
	Fixed          string   `json:"fixed,omitempty"`
	Published      string   `json:"published,omitempty"`
	// From the vuln-intel ConfigMap (design §6.1), added when the index is
	// built: CISA KEV membership, and the EPSS probability and percentile.
	KEV            bool     `json:"kev,omitempty"`
	KEVAdded       string   `json:"kev_added,omitempty"`
	KEVRansomware  bool     `json:"kev_ransomware,omitempty"`
	EPSS           *float64 `json:"epss,omitempty"`
	EPSSPercentile *float64 `json:"epss_percentile,omitempty"`
	// Go findings from govulncheck (golang.go): the Go vulnerability ID,
	// the binary it is in, and whether the vulnerable function is called
	// or only its package linked. ID is the CVE alias when there is one.
	GoID         string   `json:"go_id,omitempty"`
	Binary       string   `json:"binary,omitempty"`
	Reachability string   `json:"reachability,omitempty"`
	Symbols      []string `json:"symbols,omitempty"`
}

// target is one scanned container of one workload.
type target struct {
	Namespace string
	Workload  string // e.g. deployment/web, statefulset/db, cronjob/backup
	Container string
	Image     string
	OS        string
	ScannedAt time.Time
	Vulns     []vuln
	// Set by mergeGo: govulncheck checked this container's image.
	GoChecked  bool
	GoBinaries int
	GoRequired int // module-only Go findings, counted not listed
}

// running is one container of a running pod, for coverage: a container
// without a report was not scanned (yet), or its report was too large to
// store, and must never read as clean.
type running struct {
	Namespace string `json:"namespace"`
	Workload  string `json:"workload"`
	Container string `json:"container"`
	Image     string `json:"image"`
	// RunningSince is the pod's start time, so a container that has gone
	// unscanned for long can be told from one just rolled out.
	RunningSince string `json:"running_since,omitempty"`
	started      time.Time
}

// Only what coverage and exposure need is decoded from pods: never env,
// args, volumes or annotations. Labels are used only to match Service
// selectors and are never returned.
type podList struct {
	Metadata struct {
		Continue string `json:"continue"`
	} `json:"metadata"`
	Items []struct {
		Metadata struct {
			Name            string            `json:"name"`
			Namespace       string            `json:"namespace"`
			Labels          map[string]string `json:"labels"`
			OwnerReferences []struct {
				Kind string `json:"kind"`
				Name string `json:"name"`
			} `json:"ownerReferences"`
		} `json:"metadata"`
		Spec struct {
			HostNetwork    bool           `json:"hostNetwork"`
			Containers     []podContainer `json:"containers"`
			InitContainers []podContainer `json:"initContainers"`
		} `json:"spec"`
		Status struct {
			Phase     string    `json:"phase"`
			StartTime time.Time `json:"startTime"`
		} `json:"status"`
	} `json:"items"`
}

type podContainer struct {
	Name  string `json:"name"`
	Image string `json:"image"`
	// Always on an init container makes it a native sidecar: it runs for
	// the pod's lifetime, like a main container.
	RestartPolicy string `json:"restartPolicy"`
	Ports         []struct {
		Name          string `json:"name"`
		ContainerPort int    `json:"containerPort"`
	} `json:"ports"`
}

// podInfo is what exposure needs from one running pod: its workload, labels
// (for Service selectors), whether it is on the host network, and each
// long-running container's declared ports (to resolve a Service's
// targetPort to the container that serves it).
type podInfo struct {
	Namespace   string
	Workload    string
	Labels      map[string]string
	HostNetwork bool
	Containers  []containerPorts
}

type containerPorts struct {
	Name  string
	Ports []namedPort
}

type namedPort struct {
	Name string
	Port int
}

// index caches every visible report, compacted and enriched with the
// exploit intelligence, and the running containers, for ttl.
type index struct {
	g   Getter
	now func() time.Time
	ttl time.Duration
	// intelPath and policyPath are the vuln-intel and vuln-policy
	// ConfigMaps' API paths; empty when unset.
	intelPath  string
	policyPath string
	// advisoriesPath is the Phase 3 reader's records ConfigMap; empty when
	// unset (the advisories tool then says not_configured).
	advisoriesPath string
	// govulnPath is the govuln ConfigMap (Go reachability); empty when unset.
	govulnPath string
	golang     goStatus
	mu         sync.Mutex
	at         time.Time
	targets    []target
	running    []running
	pods       []podInfo
	intel      intelStatus
	policy     policy
}

// snap is everything the index holds at one refresh.
type snap struct {
	targets []target
	running []running
	pods    []podInfo
	intel   intelStatus
	policy  policy
	at      time.Time
}

func newIndex(g Getter, now func() time.Time, ttl time.Duration) *index {
	return &index{g: g, now: now, ttl: ttl}
}

// get returns the cached targets, refreshing them when older than ttl.
func (ix *index) get(ctx context.Context) ([]target, time.Time, error) {
	ts, _, at, err := ix.getAll(ctx)
	return ts, at, err
}

// getAll returns the cached targets and running containers.
func (ix *index) getAll(ctx context.Context) ([]target, []running, time.Time, error) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if ix.targets != nil && ix.now().Sub(ix.at) < ix.ttl {
		return ix.targets, ix.running, ix.at, nil
	}
	var all []target
	cont := ""
	for {
		path := reportsPath + "?limit=" + strconv.Itoa(pageSize)
		if cont != "" {
			path += "&continue=" + url.QueryEscape(cont)
		}
		var l list
		if err := ix.g.Get(ctx, path, &l); err != nil {
			return nil, nil, time.Time{}, err
		}
		for _, r := range l.Items {
			if hiddenNamespace(r.Metadata.Namespace) || hiddenNamespace(r.Metadata.Labels["trivy-operator.resource.namespace"]) {
				continue
			}
			all = append(all, compact(r))
		}
		if cont = l.Metadata.Continue; cont == "" {
			break
		}
	}
	if all == nil {
		all = []target{}
	}
	run, pods, err := ix.runningContainers(ctx)
	if err != nil {
		return nil, nil, time.Time{}, err
	}
	goByImage, gst := ix.loadGovuln(ctx)
	mergeGo(all, run, goByImage)
	in, st := ix.loadIntel(ctx)
	enrich(all, in)
	ix.golang = gst
	ix.policy = ix.loadPolicy(ctx)
	ix.targets, ix.running, ix.pods, ix.intel, ix.at = all, run, pods, st, ix.now()
	return all, run, ix.at, nil
}

// snapshot returns everything the index holds, refreshing it if needed.
func (ix *index) snapshot(ctx context.Context) (snap, error) {
	ts, run, at, err := ix.getAll(ctx)
	if err != nil {
		return snap{}, err
	}
	ix.mu.Lock()
	defer ix.mu.Unlock()
	return snap{targets: ts, running: run, pods: ix.pods, intel: ix.intel, policy: ix.policy, at: at}, nil
}

// intelInfo returns the current intel status (after a refresh).
func (ix *index) intelInfo() intelStatus {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	return ix.intel
}

// runningContainers lists the main containers and native sidecars of
// running pods, keyed the
// way reports are: pods owned by Jobs are skipped (short-lived; their
// CronJob or Job is what gets scanned), and static pods are owned by their
// Node, so they're named pod/<name> as the scanner names them.
func (ix *index) runningContainers(ctx context.Context) ([]running, []podInfo, error) {
	var out []running
	var pods []podInfo
	cont := ""
	for {
		path := podsPath + "?limit=200"
		if cont != "" {
			path += "&continue=" + url.QueryEscape(cont)
		}
		var l podList
		if err := ix.g.Get(ctx, path, &l); err != nil {
			return nil, nil, err
		}
		for _, p := range l.Items {
			if p.Status.Phase != "Running" || hiddenNamespace(p.Metadata.Namespace) {
				continue
			}
			kind, name := "Pod", p.Metadata.Name
			if len(p.Metadata.OwnerReferences) > 0 {
				o := p.Metadata.OwnerReferences[0]
				switch o.Kind {
				case "Job":
					continue
				case "Node":
				default:
					kind, name = o.Kind, o.Name
				}
			}
			w := workloadName(kind, name)
			pi := podInfo{Namespace: p.Metadata.Namespace, Workload: w, Labels: p.Metadata.Labels, HostNetwork: p.Spec.HostNetwork}
			cs := p.Spec.Containers
			for _, c := range p.Spec.InitContainers {
				if c.RestartPolicy == "Always" {
					cs = append(cs, c)
				}
			}
			for _, c := range cs {
				r := running{Namespace: p.Metadata.Namespace, Workload: w,
					Container: clean(c.Name, reToken, 63), Image: clean(c.Image, rePackage, 200), started: p.Status.StartTime}
				if !r.started.IsZero() {
					r.RunningSince = r.started.UTC().Format(time.RFC3339)
				}
				out = append(out, r)
				cp := containerPorts{Name: r.Container}
				for _, port := range c.Ports {
					cp.Ports = append(cp.Ports, namedPort{Name: port.Name, Port: port.ContainerPort})
				}
				pi.Containers = append(pi.Containers, cp)
			}
			pods = append(pods, pi)
		}
		if cont = l.Metadata.Continue; cont == "" {
			break
		}
	}
	if out == nil {
		out = []running{}
	}
	return out, pods, nil
}

// notScanned returns the running containers no report covers, deduplicated
// (a Deployment's replicas are one entry).
func notScanned(ts []target, run []running) []running {
	have := map[string]bool{}
	for _, t := range ts {
		have[t.Namespace+"/"+t.Workload+"/"+t.Container] = true
	}
	seen := map[string]bool{}
	out := []running{}
	for _, r := range run {
		k := r.Namespace + "/" + r.Workload + "/" + r.Container
		if have[k] || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Namespace+out[i].Workload+out[i].Container < out[j].Namespace+out[j].Workload+out[j].Container
	})
	return out
}

func compact(r rawReport) target {
	l := r.Metadata.Labels
	t := target{
		Namespace: r.Metadata.Namespace,
		Workload:  workloadName(l["trivy-operator.resource.kind"], l["trivy-operator.resource.name"]),
		Container: clean(l["trivy-operator.container.name"], reToken, 63),
		Image:     imageRef(r.Report.Artifact.Repository, r.Report.Artifact.Tag, r.Report.Artifact.Digest),
		ScannedAt: r.Report.UpdateTimestamp,
	}
	if r.Report.OS.Family != "" {
		t.OS = strings.TrimSpace(clean(r.Report.OS.Family, reToken, 20) + " " + clean(r.Report.OS.Name, reVersion, 20))
	}
	// A package can be listed more than once for one vulnerability (several
	// files in the image); keep the first, so every tool counts it once.
	seen := map[string]bool{}
	for _, v := range r.Report.Vulnerabilities {
		if k := v.ID + "\x00" + v.Resource + "\x00" + v.Installed; seen[k] {
			continue
		} else {
			seen[k] = true
		}
		vs := strings.ToUpper(v.Severity)
		if !validSeverity[vs] {
			vs = "UNKNOWN"
		}
		var score *float64
		if v.Score != nil && *v.Score >= 0 && *v.Score <= 10 {
			s := *v.Score
			score = &s
		}
		t.Vulns = append(t.Vulns, vuln{
			ID:             cleanID(v.ID),
			Severity:       effectiveSeverity(vs, score),
			VendorSeverity: vs,
			CVSS:           score,
			Package:        clean(v.Resource, rePackage, 128),
			Installed:      clean(v.Installed, reVersion, 80),
			Fixed:          clean(v.Fixed, reVersionList, 120),
			Published:      cleanDate(v.Published),
		})
	}
	return t
}

var validSeverity = map[string]bool{"CRITICAL": true, "HIGH": true, "MEDIUM": true, "LOW": true, "UNKNOWN": true}

var sevRank = map[string]int{"CRITICAL": 4, "HIGH": 3, "MEDIUM": 2, "LOW": 1, "UNKNOWN": 0}

// effectiveSeverity is the scanner's severity, or, when that is UNKNOWN
// (the distribution hasn't rated it yet), one derived from the CVSS score
// with the CVSS v3 bands. Unrated findings are common and can be serious:
// an unrated CVSS 8.1 remote code execution in apt was in the first scan.
func effectiveSeverity(vendor string, score *float64) string {
	if vendor != "UNKNOWN" || score == nil {
		return vendor
	}
	switch s := *score; {
	case s >= 9:
		return "CRITICAL"
	case s >= 7:
		return "HIGH"
	case s >= 4:
		return "MEDIUM"
	case s > 0:
		return "LOW"
	}
	return "UNKNOWN"
}

// workloadName turns the report's owner into the object a person manages:
// a ReplicaSet named <deployment>-<pod-template-hash> becomes deployment/<name>.
func workloadName(kind, name string) string {
	kind, name = strings.ToLower(clean(kind, reToken, 40)), clean(name, reToken, 253)
	if kind == "replicaset" {
		if i := strings.LastIndexByte(name, '-'); i > 0 && reTemplateHash.MatchString(name[i+1:]) {
			return "deployment/" + name[:i]
		}
	}
	return kind + "/" + name
}

func imageRef(repo, tag, digest string) string {
	ref := clean(repo, rePackage, 200)
	if tag != "" && !strings.Contains(tag, "/") {
		ref += ":" + clean(tag, reVersion, 128)
	} else if digest != "" {
		ref += "@" + clean(digest, reVersion, 80)
	}
	return ref
}

// Everything returned comes from scanned images, which their authors
// control, so each field must match a narrow pattern; anything else is
// replaced character by character with "_". No spaces survive, so no
// sentence does either.
var (
	reID           = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,15}(-[0-9A-Za-z]{1,16}){1,5}$`)
	reToken        = regexp.MustCompile(`[^a-z0-9A-Z._-]`)
	rePackage      = regexp.MustCompile(`[^A-Za-z0-9._+/@:~-]`)
	reVersion      = regexp.MustCompile(`[^A-Za-z0-9._+:~-]`)
	reVersionList  = regexp.MustCompile(`[^A-Za-z0-9._+:~, -]`)
	reTemplateHash = regexp.MustCompile(`^[bcdfghjklmnpqrstvwxz2456789]{5,10}$`)
)

func clean(s string, bad *regexp.Regexp, max int) string {
	if len(s) > max {
		s = s[:max] + "…"
	}
	return bad.ReplaceAllString(s, "_")
}

func cleanID(s string) string {
	if reID.MatchString(s) {
		return s
	}
	return "INVALID-ID"
}

func cleanDate(s string) string {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC().Format("2006-01-02")
	}
	return ""
}
