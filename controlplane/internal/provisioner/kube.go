// SPDX-License-Identifier: Apache-2.0

package provisioner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
)

// Kube is the provisioner's whole view of Kubernetes: Secrets and Pods in
// one namespace. (RBAC grants exactly this; deploy/base.)
type Kube interface {
	CreateSecret(ctx context.Context, obj map[string]any) error
	CreatePod(ctx context.Context, obj map[string]any) error
	Delete(ctx context.Context, kind, name string) error // kind: pods | secrets
	ListPods(ctx context.Context, selector string) ([]PodRef, error)
	// PodStatus and Logs read a finished verifier (M3).
	PodStatus(ctx context.Context, name string) (PodStatus, error)
	Logs(ctx context.Context, pod, container string, limitBytes int) (string, error)
}

// PodStatus: containers' exit codes as the kubelet reported them (nil: not
// terminated), and the pod's reason (e.g. DeadlineExceeded).
type PodStatus struct {
	Phase    string
	Reason   string
	InitExit map[string]int
	Exit     map[string]*int
}

type PodRef struct {
	Name   string
	Labels map[string]string
	Phase  string
}

// HTTPKube talks to the API server with the service account token (stdlib
// only: the control plane's dependency boundary).
type HTTPKube struct {
	APIServer, Namespace, TokenFile string
	Client                          *http.Client
}

var ErrNotFound = fmt.Errorf("not found")

func (k *HTTPKube) do(ctx context.Context, method, path string, body any) ([]byte, int, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, k.APIServer+path, rd)
	if err != nil {
		return nil, 0, err
	}
	if k.TokenFile != "" {
		tok, err := os.ReadFile(k.TokenFile)
		if err != nil {
			return nil, 0, err
		}
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(tok)))
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := k.Client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	return b, resp.StatusCode, err
}

func (k *HTTPKube) base(kind string) string {
	return "/api/v1/namespaces/" + url.PathEscape(k.Namespace) + "/" + kind
}

func (k *HTTPKube) create(ctx context.Context, kind string, obj map[string]any) error {
	b, code, err := k.do(ctx, http.MethodPost, k.base(kind), obj)
	if err != nil {
		return err
	}
	if code != http.StatusCreated {
		return fmt.Errorf("create %s: status %d: %s", kind, code, apiMessage(b))
	}
	return nil
}

func (k *HTTPKube) CreateSecret(ctx context.Context, obj map[string]any) error {
	return k.create(ctx, "secrets", obj)
}
func (k *HTTPKube) CreatePod(ctx context.Context, obj map[string]any) error {
	return k.create(ctx, "pods", obj)
}

func (k *HTTPKube) Delete(ctx context.Context, kind, name string) error {
	if kind != "pods" && kind != "secrets" {
		return fmt.Errorf("delete %s: not allowed", kind)
	}
	b, code, err := k.do(ctx, http.MethodDelete, k.base(kind)+"/"+url.PathEscape(name), map[string]any{"gracePeriodSeconds": 0})
	switch {
	case err != nil:
		return err
	case code == http.StatusNotFound:
		return ErrNotFound
	case code != http.StatusOK && code != http.StatusAccepted:
		return fmt.Errorf("delete %s/%s: status %d: %s", kind, name, code, apiMessage(b))
	}
	return nil
}

func (k *HTTPKube) ListPods(ctx context.Context, selector string) ([]PodRef, error) {
	b, code, err := k.do(ctx, http.MethodGet, k.base("pods")+"?"+url.Values{"labelSelector": {selector}}.Encode(), nil)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("list pods: status %d: %s", code, apiMessage(b))
	}
	var pl struct {
		Items []struct {
			Metadata struct {
				Name   string            `json:"name"`
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
			Status struct {
				Phase string `json:"phase"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(b, &pl); err != nil {
		return nil, err
	}
	out := make([]PodRef, 0, len(pl.Items))
	for _, p := range pl.Items {
		out = append(out, PodRef{Name: p.Metadata.Name, Labels: p.Metadata.Labels, Phase: p.Status.Phase})
	}
	return out, nil
}

func (k *HTTPKube) PodStatus(ctx context.Context, name string) (PodStatus, error) {
	var out PodStatus
	b, code, err := k.do(ctx, http.MethodGet, k.base("pods")+"/"+url.PathEscape(name), nil)
	switch {
	case err != nil:
		return out, err
	case code == http.StatusNotFound:
		return out, ErrNotFound
	case code != http.StatusOK:
		return out, fmt.Errorf("get pod: status %d: %s", code, apiMessage(b))
	}
	type cs struct {
		Name  string `json:"name"`
		State struct {
			Terminated *struct {
				ExitCode int `json:"exitCode"`
			} `json:"terminated"`
		} `json:"state"`
	}
	var p struct {
		Status struct {
			Phase  string `json:"phase"`
			Reason string `json:"reason"`
			Init   []cs   `json:"initContainerStatuses"`
			Main   []cs   `json:"containerStatuses"`
		} `json:"status"`
	}
	if err := json.Unmarshal(b, &p); err != nil {
		return out, err
	}
	out.Phase, out.Reason = p.Status.Phase, p.Status.Reason
	out.InitExit, out.Exit = map[string]int{}, map[string]*int{}
	for _, c := range p.Status.Init {
		if c.State.Terminated != nil {
			out.InitExit[c.Name] = c.State.Terminated.ExitCode
		}
	}
	for _, c := range p.Status.Main {
		if c.State.Terminated != nil {
			code := c.State.Terminated.ExitCode
			out.Exit[c.Name] = &code
		}
	}
	return out, nil
}

func (k *HTTPKube) Logs(ctx context.Context, pod, container string, limitBytes int) (string, error) {
	q := url.Values{"container": {container}, "tailLines": {"400"}, "limitBytes": {fmt.Sprint(limitBytes * 4)}}
	b, code, err := k.do(ctx, http.MethodGet, k.base("pods")+"/"+url.PathEscape(pod)+"/log?"+q.Encode(), nil)
	if err != nil {
		return "", err
	}
	if code != http.StatusOK {
		return "", fmt.Errorf("logs: status %d", code)
	}
	return string(b), nil
}

func apiMessage(b []byte) string {
	var s struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(b, &s) == nil && s.Message != "" {
		if len(s.Message) > 300 {
			return s.Message[:300]
		}
		return s.Message
	}
	return ""
}
