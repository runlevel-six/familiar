// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

const repoKey = "repo-read-broker-key-0123456789abcdef"

// reposPolicy: three GitHub repositories and a Gitea one; project app-a may
// read app-a and app-p (private), project app-b reads nothing.
func reposPolicy(t *testing.T, e *env) {
	t.Helper()
	raw, _ := os.ReadFile("../policy/testdata/policy.json")
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	doc["repos"] = []map[string]any{
		{"id": "app-a", "project": "app-a", "upstream": "github:example/app-a", "default_branch": "main", "context_class": "public", "toolchain": "go"},
		{"id": "app-p", "project": "app-a", "upstream": "github:example/app-p", "default_branch": "master", "context_class": "internal-private", "toolchain": "go", "private": true},
		{"id": "app-b", "project": "app-b", "upstream": "github:example/app-b", "default_branch": "main", "context_class": "public", "toolchain": "go"},
		{"id": "app-a-deploy", "project": "app-a", "upstream": "gitea:apps/app-a-deploy", "default_branch": "main", "context_class": "internal-private", "toolchain": "kustomize"},
	}
	// The execution template allows repo.read too (site policy: tmpl-reasoning).
	for _, tm := range doc["templates"].([]any) {
		if m := tm.(map[string]any); m["id"] == "tmpl-reasoning" {
			m["actions"] = append(m["actions"].([]any), "repo.read")
		}
	}
	doc["rules"] = append(doc["rules"].([]any), map[string]any{"id": "repo-read", "actions": []string{"repo.read"}, "effect": "allow"})
	grants, _ := doc["grants"].([]any)
	doc["grants"] = append(grants, map[string]any{"id": "g-read-app-a", "project": "app-a", "responsibility": "*", "authority": "A1",
		"actions": []string{"model.invoke", "repo.read"}, "resources": []string{"model:*", "repo:app-a", "repo:app-p"}},
		map[string]any{"id": "g-model-app-b", "project": "app-b", "responsibility": "*", "authority": "A1",
			"actions": []string{"model.invoke"}, "resources": []string{"model:*"}})
	b, _ := json.Marshal(doc)
	if err := e.svc.Policy.Load(b); err != nil {
		t.Fatal(err)
	}
}

func TestBrokerRepos(t *testing.T) {
	e := brokerEnv(t)
	bs, err := NewBrokerSet([]Broker{
		{Name: "forge", TokenSHA256: hashKey(forgeKey), Actions: []string{"forge.*"}},
		{Name: "repo-read", TokenSHA256: hashKey(repoKey), Actions: []string{"repo.read"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	e.svc.Brokers = bs
	reposPolicy(t, e)
	list := func(key, tok string) (int, []string) {
		body, _ := json.Marshal(map[string]string{"execution_token": tok})
		c, b := e.do(e.svc.BrokerHandler(), req{"POST", "/b/repos", string(body), map[string]string{"Authorization": "Bearer " + key}})
		var ids []string
		if rs, ok := b["repos"].([]any); ok {
			for _, r := range rs {
				ids = append(ids, r.(map[string]any)["id"].(string))
			}
		}
		return c, ids
	}

	// The broker's copy: every GitHub repository, no Gitea one.
	if c, ids := list(repoKey, ""); c != 200 || len(ids) != 3 || ids[0] != "app-a" || ids[1] != "app-p" || ids[2] != "app-b" {
		t.Fatalf("all: %d %v", c, ids)
	}
	if c, _ := list(forgeKey, ""); c != 403 {
		t.Fatal("a broker without repo.read listed repositories:", c)
	}

	// A conversation in app-a: its project's two, not app-b's.
	conv := func(id, project, actions string) string {
		body := `{"id":"` + id + `","project":"` + project + `","responsibility":"conversation","context_class":"internal-shareable","objective":"talk",
 "deadline_hours":24,"budget_usd":1,"scope":{"actions":[` + actions + `],"resources":["model:*","repo:*"]}}`
		if c, b := e.do(e.owner, req{"POST", "/api/assignments", body, e.ownerHdr()}); c != 201 {
			t.Fatalf("create %s: %d %v", id, c, b)
		}
		return e.startTemplate(t, id, "tmpl-reasoning")
	}
	tok := conv("c-a", "app-a", `"model.invoke","repo.read"`)
	if c, ids := list(repoKey, tok); c != 200 || len(ids) != 2 || ids[0] != "app-a" || ids[1] != "app-p" {
		t.Fatalf("app-a conversation: %d %v", c, ids)
	}
	// It names a private repository: the conversation is private now.
	if a, _ := e.svc.Ctl.Get(context.Background(), "c-a"); a.ContextClass != "internal-private" {
		t.Fatalf("class after listing a private repository: %s", a.ContextClass)
	}
	// A scope without repo.read narrows it to nothing, whatever the grant
	// (an assignment that isn't a conversation keeps the scope it was given).
	narrow := `{"id":"a-n","project":"app-a","context_class":"internal-shareable","objective":"talk",
 "deadline_hours":24,"budget_usd":1,"scope":{"actions":["model.invoke"],"resources":["model:*","repo:*"]}}`
	if c, b := e.do(e.owner, req{"POST", "/api/assignments", narrow, e.ownerHdr()}); c != 201 {
		t.Fatalf("create a-n: %d %v", c, b)
	}
	if c, ids := list(repoKey, e.startTemplate(t, "a-n", "tmpl-reasoning")); c != 200 || len(ids) != 0 {
		t.Fatalf("scope without repo.read: %d %v", c, ids)
	}
	// Another project has no grant.
	if c, ids := list(repoKey, conv("c-b", "app-b", `"model.invoke","repo.read"`)); c != 200 || len(ids) != 0 {
		t.Fatalf("app-b conversation: %d %v", c, ids)
	}
	if c, _ := list(repoKey, "not-a-token"); c != 403 {
		t.Fatal("bad token listed:", c)
	}
	// A conversation's scope comes from its class, whatever the page sent.
	stale := `{"id":"c-old","project":"app-a","responsibility":"conversation","context_class":"internal-shareable","objective":"talk",
 "deadline_hours":24,"budget_usd":1,"scope":{"actions":["model.invoke","research.search","research.fetch"],"resources":["model:*","search:*","web:*"]}}`
	if c, b := e.do(e.owner, req{"POST", "/api/assignments", stale, e.ownerHdr()}); c != 201 {
		t.Fatalf("create c-old: %d %v", c, b)
	}
	if a, _ := e.svc.Ctl.Get(context.Background(), "c-old"); !slices.Contains(a.Scope.Actions, "repo.read") || !slices.Contains(a.Scope.Resources, "repo:*") {
		t.Fatalf("stale page's scope kept: %+v", a.Scope)
	}
	private := strings.Replace(strings.Replace(stale, "c-old", "c-priv", 1), "internal-shareable", "internal-private", 1)
	if c, b := e.do(e.owner, req{"POST", "/api/assignments", private, e.ownerHdr()}); c != 201 {
		t.Fatalf("create c-priv: %d %v", c, b)
	}
	if a, _ := e.svc.Ctl.Get(context.Background(), "c-priv"); slices.Contains(a.Scope.Actions, "research.fetch") || !slices.Contains(a.Scope.Actions, "ops.read") {
		t.Fatalf("private conversation scope: %+v", a.Scope)
	}
	if !readOnlyScope([]string{"model.invoke", "repo.read"}) {
		t.Fatal("repo.read is not read-only")
	}
}
