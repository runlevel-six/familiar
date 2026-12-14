// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

// kube is the few Kubernetes API calls the service makes: in the sessions
// namespace, create, read and delete pods, PVCs and Secrets; in the builder's,
// list pods (sessions yield to builds). Its Roles allow nothing else, and an admission policy it can't change decides
// what a session pod may look like (deploy/v2/familiar/62-sessions.yaml).
type kube struct {
	base      string
	tokenFile string
	http      *http.Client
}

var errNotFound = errors.New("not found")

type apiStatusError struct {
	code int
	msg  string
}

func (e *apiStatusError) Error() string { return fmt.Sprintf("kubernetes: HTTP %d: %s", e.code, e.msg) }

func inCluster() (*kube, error) {
	const sa = "/var/run/secrets/kubernetes.io/serviceaccount"
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return nil, errors.New("not in a cluster (KUBERNETES_SERVICE_HOST unset)")
	}
	ca, err := os.ReadFile(sa + "/ca.crt")
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, errors.New("no certificates in ca.crt")
	}
	return &kube{base: "https://" + net.JoinHostPort(host, port), tokenFile: sa + "/token",
		http: &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{Proxy: nil,
			TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}}, nil
}

func (k *kube) do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, k.base+path, rd)
	if err != nil {
		return err
	}
	if k.tokenFile != "" {
		tok, err := os.ReadFile(k.tokenFile) // projected tokens rotate
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(tok)))
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := k.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return errNotFound
	case resp.StatusCode >= 300:
		var st struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &st)
		return &apiStatusError{code: resp.StatusCode, msg: st.Message}
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

func isConflict(err error) bool {
	var e *apiStatusError
	return errors.As(err, &e) && e.code == http.StatusConflict
}

func (k *kube) create(ctx context.Context, ns, resource string, obj any) error {
	return k.do(ctx, http.MethodPost, fmt.Sprintf("/api/v1/namespaces/%s/%s", ns, resource), obj, nil)
}

// exists reports whether a named object is there.
func (k *kube) exists(ctx context.Context, ns, resource, name string) (bool, error) {
	err := k.do(ctx, http.MethodGet, fmt.Sprintf("/api/v1/namespaces/%s/%s/%s", ns, resource, name), nil, nil)
	if errors.Is(err, errNotFound) {
		return false, nil
	}
	return err == nil, err
}

func (k *kube) delete(ctx context.Context, ns, resource, name string) error {
	err := k.do(ctx, http.MethodDelete, fmt.Sprintf("/api/v1/namespaces/%s/%s/%s", ns, resource, name), nil, nil)
	if errors.Is(err, errNotFound) {
		return nil
	}
	return err
}

type podState struct {
	Metadata struct {
		Name              string            `json:"name"`
		Labels            map[string]string `json:"labels"`
		DeletionTimestamp string            `json:"deletionTimestamp"`
	} `json:"metadata"`
	Status struct {
		Phase      string `json:"phase"`
		PodIP      string `json:"podIP"`
		Conditions []struct {
			Type   string `json:"type"`
			Status string `json:"status"`
		} `json:"conditions"`
	} `json:"status"`
}

// scheduled reports whether a node has taken the pod.
func (p *podState) scheduled() bool {
	for _, c := range p.Status.Conditions {
		if c.Type == "PodScheduled" && c.Status == "True" {
			return true
		}
	}
	return false
}

func (p *podState) ready() bool {
	if p.Metadata.DeletionTimestamp != "" {
		return false
	}
	for _, c := range p.Status.Conditions {
		if c.Type == "Ready" {
			return c.Status == "True"
		}
	}
	return false
}

func (k *kube) getPod(ctx context.Context, ns, name string) (*podState, error) {
	var p podState
	if err := k.do(ctx, http.MethodGet, fmt.Sprintf("/api/v1/namespaces/%s/pods/%s", ns, name), nil, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

func (k *kube) listPods(ctx context.Context, ns, selector string) ([]podState, error) {
	var out struct {
		Items []podState `json:"items"`
	}
	err := k.do(ctx, http.MethodGet, fmt.Sprintf("/api/v1/namespaces/%s/pods?labelSelector=%s", ns, selector), nil, &out)
	return out.Items, err
}
