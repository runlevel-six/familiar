// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"time"
)

// podConfig is the one shape a session pod has. The admission policy in
// 62-sessions.yaml checks the same fields; a change here that it doesn't
// allow is refused by the API server.
type podConfig struct {
	namespace    string // familiar-sessions
	image        string // familiar-session@sha256:…
	brokerURL    string
	modelGate    string // model-gate's address without a port; each profile has its own (profilePorts)
	storageClass string
	storage      string // per-session volume, e.g. 1Gi
	builds       string // the builder's namespace (familiar-build), watched so sessions yield to builds; empty: don't
}

func podName(id string) string    { return "session-" + id }
func pvcName(id string) string    { return "session-" + id }
func secretName(id string) string { return "session-" + id }

// profilePorts: the profiles a session may have, each with its own
// model-gate role and port (D60). The admission policy pins the same pairs.
var profilePorts = map[string]string{"plan": "8086", "design": "8087", "research": "8085"}

// profileModels: each profile's main model, one its model-gate role allows
// (Goose's side calls use the role's other model). A model the role doesn't
// list is refused by model-gate (seen 2026-12-10: design on Sonnet).
var profileModels = map[string]string{"plan": "claude-sonnet-5-5", "design": "claude-opus-5-5", "research": "claude-sonnet-5-5"}

func sessionLabels(id, profile string) map[string]string {
	return map[string]string{"app.kubernetes.io/name": "session", "app.kubernetes.io/part-of": "familiar",
		"familiar/profile": profile, "familiar/kind": "session", "familiar/session": id}
}

func (c podConfig) secret(id, profile, clientToken string) map[string]any {
	return map[string]any{"apiVersion": "v1", "kind": "Secret",
		"metadata": map[string]any{"name": secretName(id), "labels": sessionLabels(id, profile)},
		"type":     "Opaque",
		"data":     map[string]string{"token": base64.StdEncoding.EncodeToString([]byte(clientToken))}}
}

func (c podConfig) pvc(id, profile string) map[string]any {
	return map[string]any{"apiVersion": "v1", "kind": "PersistentVolumeClaim",
		"metadata": map[string]any{"name": pvcName(id), "labels": sessionLabels(id, profile)},
		"spec": map[string]any{"accessModes": []string{"ReadWriteOnce"}, "storageClassName": c.storageClass,
			"resources": map[string]any{"requests": map[string]string{"storage": c.storage}}}}
}

func (c podConfig) pod(id, profile string) map[string]any {
	env := []map[string]string{
		{"name": "PROFILE_DIR", "value": "/profiles/" + profile},
		{"name": "DATA_DIR", "value": "/data"},
		{"name": "CLIENT_TOKEN_FILE", "value": "/secrets/client/token"},
		{"name": "BROKER_URL", "value": c.brokerURL},
		{"name": "HOME", "value": "/data/home"},
		{"name": "TMPDIR", "value": "/data/tmp"},
		{"name": "GOOSE_PATH_ROOT", "value": "/data/goose"},
		{"name": "GOOSE_PROVIDER", "value": "anthropic"},
		{"name": "GOOSE_MODEL", "value": profileModels[profile]},
		{"name": "ANTHROPIC_HOST", "value": c.modelGate + ":" + profilePorts[profile]},
		{"name": "ANTHROPIC_API_KEY", "value": "placeholder"}, // model-gate adds the real key
		{"name": "GOOSE_MODE", "value": "approve"},
		{"name": "GOOSE_MAX_TURNS", "value": "30"},
		{"name": "GOOSE_CONTEXT_LIMIT", "value": "200000"},
		{"name": "GOOSE_DISABLE_KEYRING", "value": "1"},
		{"name": "GOOSE_TELEMETRY_ENABLED", "value": "false"},
		{"name": "GOOSE_TELEMETRY_OFF", "value": "1"},
		{"name": "RUST_LOG", "value": "info"},
	}
	return map[string]any{"apiVersion": "v1", "kind": "Pod",
		"metadata": map[string]any{"name": podName(id), "labels": sessionLabels(id, profile),
			"annotations": map[string]string{
				"io.katacontainers.config.hypervisor.kernel_params": "systemd.mask=chrony.service systemd.mask=systemd-timesyncd.service"}},
		"spec": map[string]any{
			"serviceAccountName":           "session-" + profile,
			"automountServiceAccountToken": false,
			"enableServiceLinks":           false,
			"priorityClassName":            "familiar-low",
			"runtimeClassName":             "kata",
			"restartPolicy":                "Always",
			"dnsConfig":                    map[string]any{"options": []map[string]string{{"name": "ndots", "value": "1"}}},
			"securityContext": map[string]any{"runAsNonRoot": true, "runAsUser": 65532, "runAsGroup": 65532, "fsGroup": 65532,
				"fsGroupChangePolicy": "OnRootMismatch", "seccompProfile": map[string]string{"type": "RuntimeDefault"}},
			"containers": []map[string]any{{
				"name":  "session",
				"image": c.image,
				"args":  []string{"--", "/usr/local/bin/goose", "acp"},
				"env":   env,
				"ports": []map[string]any{{"name": "acp", "containerPort": 8090}, {"name": "health", "containerPort": 8091}},
				// Never a probe on the ACP port: it would count as a client.
				"readinessProbe": map[string]any{"httpGet": map[string]any{"path": "/readyz", "port": "health"}, "periodSeconds": 5},
				"livenessProbe":  map[string]any{"httpGet": map[string]any{"path": "/healthz", "port": "health"}, "periodSeconds": 30, "failureThreshold": 3},
				"securityContext": map[string]any{"allowPrivilegeEscalation": false, "readOnlyRootFilesystem": true,
					"runAsNonRoot": true, "capabilities": map[string]any{"drop": []string{"ALL"}}},
				"resources": map[string]any{"requests": map[string]string{"cpu": "100m", "memory": "160Mi"},
					"limits": map[string]string{"memory": "512Mi"}},
				"volumeMounts": []map[string]any{
					{"name": "data", "mountPath": "/data"},
					{"name": "client", "mountPath": "/secrets/client", "readOnly": true},
					{"name": "tmp", "mountPath": "/tmp"},
				},
			}},
			"volumes": []map[string]any{
				{"name": "data", "persistentVolumeClaim": map[string]any{"claimName": pvcName(id)}},
				{"name": "client", "secret": map[string]any{"secretName": secretName(id), "defaultMode": 0o440,
					"items": []map[string]string{{"key": "token", "path": "token"}}}},
				{"name": "tmp", "emptyDir": map[string]any{"sizeLimit": "64Mi"}},
			},
		},
	}
}

// pods is how the service starts, finds and stops session pods.
type pods struct {
	k   *kube
	cfg podConfig
}

// ensure makes the Secret, volume and pod a session needs, as far as they
// don't exist yet, and waits until the pod is ready. It returns its IP.
// It looks before it creates: quota admission counts a create before the
// API server finds the object exists, so "create, ignore AlreadyExists"
// would fill the namespace's quota on every reattach (seen 2026-12-09).
func (p *pods) ensure(ctx context.Context, id, profile, clientToken string) (string, error) {
	if _, ok := profilePorts[profile]; !ok {
		return "", fmt.Errorf("unknown profile %q", profile)
	}
	ns := p.cfg.namespace
	for _, step := range []struct {
		res string
		obj map[string]any
	}{{"secrets", p.cfg.secret(id, profile, clientToken)}, {"persistentvolumeclaims", p.cfg.pvc(id, profile)}} {
		ok, err := p.k.exists(ctx, ns, step.res, "session-"+id)
		if err != nil {
			return "", fmt.Errorf("%s: %w", step.res, err)
		}
		if ok {
			continue
		}
		if err := p.k.create(ctx, ns, step.res, step.obj); err != nil && !isConflict(err) {
			return "", fmt.Errorf("%s: %w", step.res, err)
		}
	}
	pod, err := p.k.getPod(ctx, ns, podName(id))
	switch {
	case err == nil && pod.Metadata.DeletionTimestamp != "":
		if err := p.waitGone(ctx, id); err != nil {
			return "", err
		}
		pod = nil
	case errors.Is(err, errNotFound):
		pod = nil
	case err != nil:
		return "", fmt.Errorf("pod: %w", err)
	}
	if pod == nil {
		if err := p.k.create(ctx, ns, "pods", p.cfg.pod(id, profile)); err != nil && !isConflict(err) {
			return "", fmt.Errorf("pod: %w", err)
		}
	}
	for {
		pod, err := p.k.getPod(ctx, ns, podName(id))
		if err == nil && pod.ready() && pod.Status.PodIP != "" {
			return pod.Status.PodIP, nil
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("session pod not ready: %w", ctx.Err())
		case <-time.After(2 * time.Second):
		}
	}
}

// stop deletes the pod and waits for it to go; the volume and Secret stay.
func (p *pods) stop(ctx context.Context, id string) error {
	if err := p.k.delete(ctx, p.cfg.namespace, "pods", podName(id)); err != nil {
		return err
	}
	return p.waitGone(ctx, id)
}

func (p *pods) waitGone(ctx context.Context, id string) error {
	for {
		if _, err := p.k.getPod(ctx, p.cfg.namespace, podName(id)); err != nil {
			if errors.Is(err, errNotFound) {
				return nil
			}
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// remove deletes everything of a session in the cluster.
func (p *pods) remove(ctx context.Context, id string) error {
	if err := p.stop(ctx, id); err != nil {
		return err
	}
	for _, res := range []string{"persistentvolumeclaims", "secrets"} {
		if err := p.k.delete(ctx, p.cfg.namespace, res, "session-"+id); err != nil {
			return err
		}
	}
	return nil
}

// running lists the ids of sessions that have a pod.
func (p *pods) running(ctx context.Context) ([]string, error) {
	items, err := p.k.listPods(ctx, p.cfg.namespace, "familiar%2Fkind%3Dsession")
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, it := range items {
		if id := it.Metadata.Labels["familiar/session"]; id != "" {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// buildState is what the builder's pods are doing. Sessions yield to builds:
// the node's memory is mostly reserved, and a session pod (~480 Mi with
// Kata) can be what keeps a build step from being scheduled (2026-12-10).
type buildState struct {
	Active  bool // a build step's pod exists and hasn't finished
	Waiting bool // one is pending without a node
}

// builds reports what the builder's step pods are doing.
func (p *pods) builds(ctx context.Context) (buildState, error) {
	if p.cfg.builds == "" {
		return buildState{}, nil
	}
	items, err := p.k.listPods(ctx, p.cfg.builds, "familiar%2Fbuild")
	if err != nil {
		return buildState{}, err
	}
	return buildsFrom(items), nil
}

func buildsFrom(items []podState) buildState {
	var b buildState
	for _, it := range items {
		if it.Metadata.DeletionTimestamp != "" || (it.Status.Phase != "Pending" && it.Status.Phase != "Running") {
			continue
		}
		b.Active = true
		if it.Status.Phase == "Pending" && !it.scheduled() {
			b.Waiting = true
		}
	}
	return b
}
