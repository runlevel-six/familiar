// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"strings"
	"testing"
)

func TestModelClasses(t *testing.T) {
	ms := func(vs ...string) ModelClass {
		m := ModelClass{Class: "opus"}
		for _, v := range vs {
			m.Versions = append(m.Versions, ModelVersion{ID: v})
		}
		return m
	}
	classes, err := checkModels([]ModelClass{ms("claude-opus-5-5", "claude-opus-5-6")})
	if err != nil {
		t.Fatal(err)
	}
	got, err := expandModelClasses([]string{"repo:a", "model-class:opus"}, classes)
	if err != nil || strings.Join(got, " ") != "repo:a model:claude-opus-5-5 model:claude-opus-5-6" {
		t.Fatal(got, err)
	}
	for _, r := range []string{"model-class:sonnet", "model-class:*", "model-class:"} {
		if _, err := expandModelClasses([]string{r}, classes); err == nil {
			t.Errorf("%s accepted", r)
		}
	}
	for name, bad := range map[string][]ModelClass{
		"no versions": {ms()}, "same class twice": {ms("a"), ms("b")}, "same version twice": {ms("a", "a")},
		"a pattern for a version": {ms("claude-*")}, "class name": {{Class: "Opus*", Versions: []ModelVersion{{ID: "a"}}}},
	} {
		if _, err := checkModels(bad); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
