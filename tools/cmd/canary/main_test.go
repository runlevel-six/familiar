// SPDX-License-Identifier: Apache-2.0

package main

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCanary(t *testing.T) {
	for _, tt := range []struct {
		healthy string
		code    int
	}{{"true", 200}, {"false", 503}} {
		h := handler("hi", tt.healthy)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/healthz", nil))
		if w.Code != tt.code {
			t.Errorf("healthy=%s: %d", tt.healthy, w.Code)
		}
		w = httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
		if w.Code != 200 || !strings.Contains(w.Body.String(), "hi") {
			t.Errorf("index: %d %q", w.Code, w.Body.String())
		}
	}
}
