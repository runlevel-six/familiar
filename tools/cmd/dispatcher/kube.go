// SPDX-License-Identifier: Apache-2.0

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

// kubeAPI is the dispatcher's own small Kubernetes client: the shared
// internal/kube is read-only by design (cluster-read uses it), and only the
// dispatcher may create things, in one namespace, under its RBAC: Jobs
// (create, list, patch), Pods (list, for which container failed) and Secrets
// (create, delete: the per-step build tokens).
type kubeAPI struct {
	c  *kube.Client
	ns string
}

var errKubeNotFound = errors.New("not found")

func (k *kubeAPI) do(ctx context.Context, method, path, contentType string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, k.c.BaseURL+path, body)
	if err != nil {
		return err
	}
	if k.c.TokenFile != "" {
		tok, err := os.ReadFile(k.c.TokenFile)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(tok)))
	}
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := k.c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return err
	}
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return errKubeNotFound
	case resp.StatusCode >= 300:
		return fmt.Errorf("%s %s: %s %.300s", method, strings.SplitN(path, "?", 2)[0], resp.Status, b)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(b, out)
}

// job is the part of a batch/v1 Job the dispatcher reads.
type job struct {
	Metadata struct {
		Name              string            `json:"name"`
		Labels            map[string]string `json:"labels"`
		Annotations       map[string]string `json:"annotations"`
		CreationTimestamp string            `json:"creationTimestamp"`
	} `json:"metadata"`
	Status struct {
		StartTime  string `json:"startTime"`
		Conditions []struct {
			Type   string `json:"type"`
			Status string `json:"status"`
			Reason string `json:"reason"`
		} `json:"conditions"`
	} `json:"status"`
}

// state is running, succeeded or failed.
func (j job) state() string {
	for _, c := range j.Status.Conditions {
		if c.Status != "True" {
			continue
		}
		switch c.Type {
		case "Complete", "SuccessCriteriaMet":
			return "succeeded"
		case "Failed", "FailureTarget":
			return "failed"
		}
	}
	return "running"
}

func (j job) failReason() string {
	for _, c := range j.Status.Conditions {
		if (c.Type == "Failed" || c.Type == "FailureTarget") && c.Status == "True" {
			return c.Reason
		}
	}
	return ""
}

func (k *kubeAPI) listJobs(ctx context.Context, selector string) ([]job, error) {
	var l struct {
		Items []job `json:"items"`
	}
	err := k.do(ctx, http.MethodGet, "/apis/batch/v1/namespaces/"+k.ns+"/jobs?labelSelector="+url.QueryEscape(selector), "", nil, &l)
	return l.Items, err
}

func (k *kubeAPI) createJob(ctx context.Context, j map[string]any) error {
	return k.do(ctx, http.MethodPost, "/apis/batch/v1/namespaces/"+k.ns+"/jobs", "application/json", j, nil)
}

func (k *kubeAPI) labelJob(ctx context.Context, name string, labels map[string]string) error {
	return k.do(ctx, http.MethodPatch, "/apis/batch/v1/namespaces/"+k.ns+"/jobs/"+name, "application/merge-patch+json",
		map[string]any{"metadata": map[string]any{"labels": labels}}, nil)
}

func (k *kubeAPI) createSecret(ctx context.Context, name string, labels, data map[string]string) error {
	return k.do(ctx, http.MethodPost, "/api/v1/namespaces/"+k.ns+"/secrets", "application/json", map[string]any{
		"apiVersion": "v1", "kind": "Secret",
		"metadata": map[string]any{"name": name, "labels": labels},
		"type":     "Opaque", "stringData": data,
	}, nil)
}

func (k *kubeAPI) deleteSecret(ctx context.Context, name string) error {
	err := k.do(ctx, http.MethodDelete, "/api/v1/namespaces/"+k.ns+"/secrets/"+name, "", nil, nil)
	if errors.Is(err, errKubeNotFound) {
		return nil
	}
	return err
}

// scheduling is where a Job's pod stands with the scheduler.
type scheduling struct {
	Scheduled   bool      // a node took the pod
	At          time.Time // when it did (zero if unknown)
	Unscheduled bool      // no node can take it (PodScheduled False, reason Unschedulable)
	Message     string    // the scheduler's message when Unscheduled
}

// podScheduling reports whether a Job's pod has been scheduled, and when, or
// is waiting because no node can take it, with the scheduler's message.
func (k *kubeAPI) podScheduling(ctx context.Context, jobName string) (scheduling, error) {
	var l struct {
		Items []struct {
			Status struct {
				Conditions []struct {
					Type               string `json:"type"`
					Status             string `json:"status"`
					Reason             string `json:"reason"`
					Message            string `json:"message"`
					LastTransitionTime string `json:"lastTransitionTime"`
				} `json:"conditions"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := k.do(ctx, http.MethodGet, "/api/v1/namespaces/"+k.ns+"/pods?labelSelector="+url.QueryEscape("job-name="+jobName), "", nil, &l); err != nil {
		return scheduling{}, err
	}
	var s scheduling
	for _, p := range l.Items {
		for _, c := range p.Status.Conditions {
			switch {
			case c.Type == "PodScheduled" && c.Status == "True":
				at, _ := time.Parse(time.RFC3339, c.LastTransitionTime)
				return scheduling{Scheduled: true, At: at}, nil
			case c.Type == "PodScheduled" && c.Status == "False" && c.Reason == "Unschedulable":
				s = scheduling{Unscheduled: true, Message: c.Message}
			}
		}
	}
	return s, nil
}

// setDeadline sets a running Job's deadline (seconds from its start) and
// annotates it.
func (k *kubeAPI) setDeadline(ctx context.Context, name string, seconds int, annotations map[string]string) error {
	return k.do(ctx, http.MethodPatch, "/apis/batch/v1/namespaces/"+k.ns+"/jobs/"+name, "application/merge-patch+json",
		map[string]any{"metadata": map[string]any{"annotations": annotations},
			"spec": map[string]any{"activeDeadlineSeconds": seconds}}, nil)
}

// stopJob labels and annotates a Job and ends it at once by shortening its
// deadline, which a running Job allows. The Job then fails with
// DeadlineExceeded.
func (k *kubeAPI) stopJob(ctx context.Context, name string, labels, annotations map[string]string) error {
	return k.do(ctx, http.MethodPatch, "/apis/batch/v1/namespaces/"+k.ns+"/jobs/"+name, "application/merge-patch+json",
		map[string]any{"metadata": map[string]any{"labels": labels, "annotations": annotations},
			"spec": map[string]any{"activeDeadlineSeconds": 1}}, nil)
}

// failedContainer names the first container of a Job's pod that exited
// non-zero, init containers first: verify tells a failed secret scan (init)
// from failed tests this way.
func (k *kubeAPI) failedContainer(ctx context.Context, jobName string) (string, int, error) {
	var l struct {
		Items []struct {
			Status struct {
				Init []containerStatus `json:"initContainerStatuses"`
				Main []containerStatus `json:"containerStatuses"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := k.do(ctx, http.MethodGet, "/api/v1/namespaces/"+k.ns+"/pods?labelSelector="+url.QueryEscape("job-name="+jobName), "", nil, &l); err != nil {
		return "", 0, err
	}
	for _, p := range l.Items {
		for _, cs := range append(p.Status.Init, p.Status.Main...) {
			if t := cs.State.Terminated; t != nil && t.ExitCode != 0 {
				return cs.Name, t.ExitCode, nil
			}
		}
	}
	return "", 0, nil
}

type containerStatus struct {
	Name  string `json:"name"`
	State struct {
		Terminated *struct {
			ExitCode int    `json:"exitCode"`
			Reason   string `json:"reason"`
		} `json:"terminated"`
	} `json:"state"`
}
