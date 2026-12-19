// SPDX-License-Identifier: Apache-2.0

// inventory-collect: familiar v3's in-cluster inventory collector (M2.2,
// owner 2026-12-13). A CronJob runs it every 6 hours with its own list-only
// identity: it lists the kinds the control plane normalizes (no Secrets, no
// ConfigMaps), drops what the control plane never stores (environment,
// command lines, annotations, managed fields, inline Argo CD values) and
// posts one collection to the control plane's broker API as the broker
// identity holding inventory.collect. A list it can't read is left out, so
// the collection is partial and claims nothing absent for that kind.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/kube"
)

var version = "dev"

// Kinds the control plane normalizes, and where each is listed.
var kinds = []struct{ name, path string }{
	{"namespaces", "/api/v1/namespaces"},
	{"deployments", "/apis/apps/v1/deployments"},
	{"statefulsets", "/apis/apps/v1/statefulsets"},
	{"daemonsets", "/apis/apps/v1/daemonsets"},
	{"cronjobs", "/apis/batch/v1/cronjobs"},
	{"services", "/api/v1/services"},
	{"ingresses", "/apis/networking.k8s.io/v1/ingresses"},
	{"persistentvolumeclaims", "/api/v1/persistentvolumeclaims"},
	{"storageclasses", "/apis/storage.k8s.io/v1/storageclasses"},
	{"pods", "/api/v1/pods"},
	{"applications", "/apis/argoproj.io/v1alpha1/applications"},
	// Who may reach whom (ADR-0024 §2, owner 2026-12-19).
	{"networkpolicies", "/apis/networking.k8s.io/v1/networkpolicies"},
	{"ciliumnetworkpolicies", "/apis/cilium.io/v2/ciliumnetworkpolicies"},
}

// drop: fields never sent (the control plane keeps only its projection
// anyway; these may carry secrets or inline values).
var drop = map[string]bool{"env": true, "envFrom": true, "command": true, "args": true, "annotations": true, "managedFields": true,
	"data": true, "stringData": true, "lastAppliedConfiguration": true, "helm": true, "kustomize": true, "plugin": true}

func strip(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			if !drop[k] {
				out[k] = strip(x)
			}
		}
		return out
	case []any:
		for i := range t {
			t[i] = strip(t[i])
		}
		return t
	}
	return v
}

type getter interface {
	Get(ctx context.Context, path string, out any) error
}

// list reads every page of one kind.
func list(ctx context.Context, k getter, path string) ([]any, error) {
	var items []any
	cont := ""
	for page := 0; page < 100; page++ {
		p := path + "?limit=500"
		if cont != "" {
			p += "&continue=" + url.QueryEscape(cont)
		}
		var l struct {
			Metadata struct {
				Continue string `json:"continue"`
			} `json:"metadata"`
			Items []any `json:"items"`
		}
		if err := k.Get(ctx, p, &l); err != nil {
			return nil, err
		}
		for _, it := range l.Items {
			items = append(items, strip(it))
		}
		if cont = l.Metadata.Continue; cont == "" {
			return items, nil
		}
	}
	return nil, errors.New("more than 100 pages")
}

type result struct {
	ID        string   `json:"id"`
	Complete  bool     `json:"complete"`
	Entities  int      `json:"entities"`
	Relations int      `json:"relations"`
	Skipped   []string `json:"skipped"`
	Bytes     int      `json:"bytes_sent"`
}

func run(ctx context.Context, k getter, hc *http.Client, controlURL, key, source string) (result, error) {
	lists := map[string]any{}
	var res result
	for _, kind := range kinds {
		items, err := list(ctx, k, kind.path)
		if err != nil {
			// Forbidden or not installed (no Argo CD): left out, partial.
			res.Skipped = append(res.Skipped, kind.name+": "+err.Error())
			continue
		}
		lists[kind.name] = map[string]any{"items": items}
	}
	if len(lists) == 0 {
		return res, errors.New("no list could be read")
	}
	body, err := json.Marshal(map[string]any{"source": source, "lists": lists})
	if err != nil {
		return res, err
	}
	res.Bytes = len(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, controlURL, bytes.NewReader(body))
	if err != nil {
		return res, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return res, err
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusCreated {
		return res, fmt.Errorf("control plane: %s: %s", resp.Status, strings.TrimSpace(string(out)))
	}
	if err := json.Unmarshal(out, &res); err != nil {
		return res, err
	}
	return res, nil
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	key, err := os.ReadFile(env("V3_BROKER_KEY_FILE", "/secrets/v3-broker/key"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "broker key:", err)
		os.Exit(1)
	}
	k, err := kube.InCluster()
	if err != nil {
		fmt.Fprintln(os.Stderr, "kubernetes:", err)
		os.Exit(1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	res, err := run(ctx, k, &http.Client{Timeout: 5 * time.Minute, Transport: &http.Transport{Proxy: nil}},
		env("V3_COLLECT_URL", "http://familiar-control-broker.familiar-v3.svc.cluster.local:8083/b/inventory"),
		strings.TrimSpace(string(key)), env("SOURCE", "in-cluster"))
	out, _ := json.Marshal(map[string]any{"version": version, "result": res, "error": errString(err)})
	fmt.Println(string(out))
	if err != nil {
		os.Exit(1)
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
