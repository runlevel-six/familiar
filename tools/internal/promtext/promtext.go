// SPDX-License-Identifier: Apache-2.0

// Package promtext is a tiny Prometheus text-format registry (standard library
// only) for familiar's own services: counters and gauges with labels. Declare
// the series an alert watches with Zero, so they exist at 0 from the start
// and increase() sees the first event (the containment-drill lesson, D34).
package promtext

import (
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
)

// Registry holds every series of one process.
type Registry struct {
	mu     sync.Mutex
	values map[string]float64 // "name{labels}" -> value
	help   map[string]string  // name -> help
	kind   map[string]string  // name -> counter or gauge
}

// New returns an empty registry.
func New() *Registry {
	return &Registry{values: map[string]float64{}, help: map[string]string{}, kind: map[string]string{}}
}

// Counter declares a counter.
func (r *Registry) Counter(name, help string) { r.declare(name, help, "counter") }

// Gauge declares a gauge.
func (r *Registry) Gauge(name, help string) { r.declare(name, help, "gauge") }

func (r *Registry) declare(name, help, kind string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.help[name], r.kind[name] = help, kind
}

func key(name string, kv []string) string {
	if len(kv) == 0 {
		return name
	}
	var b strings.Builder
	b.WriteString(name)
	b.WriteByte('{')
	for i := 0; i+1 < len(kv); i += 2 {
		if i > 0 {
			b.WriteByte(',')
		}
		v := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(kv[i+1])
		fmt.Fprintf(&b, `%s="%s"`, kv[i], v)
	}
	b.WriteByte('}')
	return b.String()
}

// Add adds v to a series (labels as name, value pairs).
func (r *Registry) Add(name string, v float64, kv ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.values[key(name, kv)] += v
}

// Inc adds 1.
func (r *Registry) Inc(name string, kv ...string) { r.Add(name, 1, kv...) }

// Set sets a gauge.
func (r *Registry) Set(name string, v float64, kv ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.values[key(name, kv)] = v
}

// Zero makes a series exist at 0 if it doesn't yet.
func (r *Registry) Zero(name string, kv ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := key(name, kv)
	if _, ok := r.values[k]; !ok {
		r.values[k] = 0
	}
}

// Write writes every series in the text format, sorted.
func (r *Registry) Write(w io.Writer) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	names := make([]string, 0, len(r.help))
	for n := range r.help {
		names = append(names, n)
	}
	sort.Strings(names)
	keys := make([]string, 0, len(r.values))
	for k := range r.values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, n := range names {
		if _, err := fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n", n, r.help[n], n, r.kind[n]); err != nil {
			return err
		}
		for _, k := range keys {
			if k == n || strings.HasPrefix(k, n+"{") {
				if _, err := fmt.Fprintf(w, "%s %g\n", k, r.values[k]); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// Handler serves the registry at /metrics.
func (r *Registry) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		r.Write(w)
	})
}
