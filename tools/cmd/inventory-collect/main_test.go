// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/runlevel-six/familiar/tools/internal/kube"
)

type fakeKube struct{ pages map[string]string }

func (f fakeKube) Get(_ context.Context, path string, out any) error {
	body, ok := f.pages[path]
	if !ok {
		return kube.ErrForbidden
	}
	return json.Unmarshal([]byte(body), out)
}

// Every page is read, secret-bearing fields are dropped before anything
// leaves, unreadable kinds are skipped (partial), and the collection goes to
// the control plane with the broker key.
func TestCollect(t *testing.T) {
	k := fakeKube{pages: map[string]string{
		"/api/v1/pods?limit=500": `{"metadata":{"continue":"p2"},"items":[{"metadata":{"name":"a","annotations":{"x":"y"}},
			"spec":{"containers":[{"name":"c","env":[{"name":"PASSWORD","value":"hunter2"}],"command":["--token=abc"]}]}}]}`,
		"/api/v1/pods?limit=500&continue=p2": `{"metadata":{},"items":[{"metadata":{"name":"b"}}]}`,
		"/api/v1/namespaces?limit=500":       `{"metadata":{},"items":[{"metadata":{"name":"shop"}}]}`,
	}}
	var got struct {
		Source string                    `json:"source"`
		Lists  map[string]map[string]any `json:"lists"`
	}
	var auth, raw string
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		raw = string(b)
		_ = json.Unmarshal(b, &got)
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"id":"inv-1","complete":false,"entities":3,"relations":1}`))
	}))
	defer cp.Close()
	res, err := run(context.Background(), k, cp.Client(), cp.URL, "k3y", "in-cluster")
	if err != nil {
		t.Fatal(err)
	}
	if auth != "Bearer k3y" || got.Source != "in-cluster" || res.ID != "inv-1" {
		t.Fatalf("post: %q %q %+v", auth, got.Source, res)
	}
	if pods := got.Lists["pods"]["items"].([]any); len(pods) != 2 {
		t.Fatalf("pages not merged: %d pods", len(pods))
	}
	for _, leak := range []string{"hunter2", "--token", `"annotations"`, `"env"`} {
		if strings.Contains(raw, leak) {
			t.Errorf("%s left the cluster", leak)
		}
	}
	if _, has := got.Lists["applications"]; has || len(res.Skipped) != len(kinds)-2 {
		t.Fatalf("unreadable kinds must be skipped: %v", res.Skipped)
	}
}

// A refused collection fails the run (the CronJob shows it).
func TestCollectRefused(t *testing.T) {
	k := fakeKube{pages: map[string]string{"/api/v1/namespaces?limit=500": `{"metadata":{},"items":[]}`}}
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "unknown broker", 401) }))
	defer cp.Close()
	if _, err := run(context.Background(), k, cp.Client(), cp.URL, "bad", "in-cluster"); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("want a refusal: %v", err)
	}
}
