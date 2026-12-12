// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// KubeProm reads node facts with GET requests only: the node and its pods
// from the Kubernetes API (RBAC: get nodes, list pods), memory use from
// Prometheus. No client library: the control plane's dependency boundary
// admits only the SQLite driver.
type KubeProm struct {
	APIServer string // e.g. https://kubernetes.default.svc
	TokenFile string // service account token (re-read every call: it rotates)
	Node      string
	PromURL   string // e.g. http://prometheus.monitoring:9090
	// UsedQuery returns the node's memory-used fraction; AgeQuery the age in
	// seconds of the sample behind it.
	UsedQuery, AgeQuery string
	Client              *http.Client // the API server's client (its CA)
	PromClient          *http.Client
}

// NewKubeClient trusts only the given CA bundle.
func NewKubeClient(caFile string) (*http.Client, error) {
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, errors.New("no certificates in " + caFile)
	}
	return &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil,
		TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}, nil
}

const maxBody = 32 << 20

func (k *KubeProm) getJSON(ctx context.Context, c *http.Client, u, bearer string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: status %d", req.URL.Path, resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(v)
}

type node struct {
	Status struct {
		Allocatable map[string]string `json:"allocatable"`
		Conditions  []struct {
			Type   string `json:"type"`
			Status string `json:"status"`
		} `json:"conditions"`
	} `json:"status"`
}

type resources struct {
	Requests map[string]string `json:"requests"`
}

type podList struct {
	Items []struct {
		Spec struct {
			Containers     []struct{ Resources resources } `json:"containers"`
			InitContainers []struct {
				Resources     resources `json:"resources"`
				RestartPolicy string    `json:"restartPolicy"`
			} `json:"initContainers"`
			Overhead map[string]string `json:"overhead"`
		} `json:"spec"`
		Status struct {
			Phase string `json:"phase"`
		} `json:"status"`
	} `json:"items"`
	Metadata struct {
		Continue string `json:"continue"`
	} `json:"metadata"`
}

func (k *KubeProm) Read(ctx context.Context) (Facts, error) {
	var f Facts
	var err error
	bearer := ""
	if k.TokenFile != "" { // empty: an authenticating proxy in front (site check tool)
		tok, err := os.ReadFile(k.TokenFile)
		if err != nil {
			return f, err
		}
		bearer = strings.TrimSpace(string(tok))
	}
	var n node
	if err := k.getJSON(ctx, k.Client, k.APIServer+"/api/v1/nodes/"+url.PathEscape(k.Node), bearer, &n); err != nil {
		return f, err
	}
	if f.AllocatableBytes, err = ParseBytes(n.Status.Allocatable["memory"]); err != nil || f.AllocatableBytes <= 0 {
		return f, fmt.Errorf("node allocatable memory: %v", err)
	}
	f.NodeHealthy = true
	for _, c := range n.Status.Conditions {
		bad := (c.Type == "Ready" && c.Status != "True") ||
			((c.Type == "MemoryPressure" || c.Type == "PIDPressure" || c.Type == "DiskPressure") && c.Status != "False")
		if bad {
			f.NodeHealthy, f.Unhealthy = false, c.Type+"="+c.Status
			break
		}
	}

	q := url.Values{"fieldSelector": {"spec.nodeName=" + k.Node}, "limit": {"500"}}
	for {
		var pl podList
		if err := k.getJSON(ctx, k.Client, k.APIServer+"/api/v1/pods?"+q.Encode(), bearer, &pl); err != nil {
			return f, err
		}
		for _, p := range pl.Items {
			if p.Status.Phase == "Succeeded" || p.Status.Phase == "Failed" {
				continue
			}
			// The scheduler's effective request (KEP-753): native sidecars
			// (init containers with restartPolicy Always) run beside the
			// containers and beside every regular init container started
			// after them; plus pod overhead (Kata).
			var sum, sidecars, initMax int64
			for _, c := range p.Spec.Containers {
				b, err := ParseBytes(c.Resources.Requests["memory"])
				if err != nil {
					return f, err
				}
				sum += b
			}
			for _, c := range p.Spec.InitContainers {
				b, err := ParseBytes(c.Resources.Requests["memory"])
				if err != nil {
					return f, err
				}
				if c.RestartPolicy == "Always" {
					sidecars += b
					continue
				}
				initMax = max(initMax, sidecars+b)
			}
			sum += sidecars
			oh, err := ParseBytes(p.Spec.Overhead["memory"])
			if err != nil {
				return f, err
			}
			f.RequestedBytes += max(sum, initMax) + oh
		}
		if pl.Metadata.Continue == "" {
			break
		}
		q.Set("continue", pl.Metadata.Continue)
	}

	if f.UsedFrac, err = k.promScalar(ctx, k.UsedQuery); err != nil {
		return f, fmt.Errorf("memory used: %w", err)
	}
	age, err := k.promScalar(ctx, k.AgeQuery)
	if err != nil {
		return f, fmt.Errorf("sample age: %w", err)
	}
	f.SampleAge = time.Duration(max(age, 0) * float64(time.Second))
	if f.UsedFrac < 0 || f.UsedFrac > 1 {
		return f, fmt.Errorf("memory used fraction %v out of range", f.UsedFrac)
	}
	return f, nil
}

// promScalar runs an instant query that must return exactly one sample.
func (k *KubeProm) promScalar(ctx context.Context, query string) (float64, error) {
	var r struct {
		Status string `json:"status"`
		Data   struct {
			Result []struct {
				Value [2]any `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := k.getJSON(ctx, k.PromClient, k.PromURL+"/api/v1/query?"+url.Values{"query": {query}}.Encode(), "", &r); err != nil {
		return 0, err
	}
	if r.Status != "success" || len(r.Data.Result) != 1 {
		return 0, fmt.Errorf("query returned %d series", len(r.Data.Result))
	}
	s, _ := r.Data.Result[0].Value[1].(string)
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("non-numeric sample %q", s)
	}
	return v, nil
}

// ParseBytes parses a Kubernetes memory quantity ("" is 0). Unknown forms
// are errors, so a misread never looks like free memory.
func ParseBytes(q string) (int64, error) {
	if q == "" {
		return 0, nil
	}
	mult := map[string]float64{
		"Ki": 1 << 10, "Mi": 1 << 20, "Gi": 1 << 30, "Ti": 1 << 40, "Pi": 1 << 50, "Ei": 1 << 60,
		"k": 1e3, "M": 1e6, "G": 1e9, "T": 1e12, "P": 1e15, "E": 1e18, "m": 1e-3,
	}
	num, m := q, 1.0
	for _, suf := range []string{"Ki", "Mi", "Gi", "Ti", "Pi", "Ei", "k", "M", "G", "T", "P", "E", "m"} {
		if strings.HasSuffix(q, suf) {
			num, m = strings.TrimSuffix(q, suf), mult[suf]
			break
		}
	}
	v, err := strconv.ParseFloat(num, 64)
	if err != nil || v < 0 || math.IsNaN(v) || math.IsInf(v, 0) || num == "" || strings.ContainsAny(num, "+_xXpPiInN") {
		return 0, fmt.Errorf("unrecognised quantity %q", q)
	}
	b := math.Ceil(v * m)
	if b > math.MaxInt64/2 {
		return 0, fmt.Errorf("quantity %q too large", q)
	}
	return int64(b), nil
}
