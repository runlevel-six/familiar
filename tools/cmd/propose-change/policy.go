// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/runlevel-six/familiar/tools/internal/mcp"
)

// What the broker refuses, as a second layer: Gitea's branch protection and
// the per-repository grant are the guardrail (D35), and Jase's review is the
// gate. These checks catch a hijacked proposal early and make it loud.
//
// The content checks read YAML as text. They are a tripwire, not a parser:
// flow style, anchors or odd quoting can get past them, which is why nothing
// here is relied on alone.

const (
	maxFiles     = 10
	maxFileBytes = 64 << 10 // 10 files must fit the server's 1 MiB request limit, JSON-escaped
	// OutcomePolicyDenied: refused for content that needs a human to write it
	// (host access, privilege), not because it named something hidden.
	outcomePolicyDenied = "policy_denied"
)

var (
	segmentRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)
	auditIDRe = regexp.MustCompile(`^[0-9a-f]{16}$`)

	// Kinds that are familiar's guardrails or the cluster's (T3, T4): an
	// app-manifest change never needs them.
	guardrailKinds = []string{
		"ClusterRole", "ClusterRoleBinding", "Role", "RoleBinding", "ServiceAccount",
		"NetworkPolicy", "CiliumNetworkPolicy", "CiliumClusterwideNetworkPolicy",
		"RuntimeClass", "PriorityClass", "ResourceQuota", "LimitRange", "Namespace",
		"ValidatingWebhookConfiguration", "MutatingWebhookConfiguration",
		"ValidatingAdmissionPolicy", "ValidatingAdmissionPolicyBinding",
		"CustomResourceDefinition", "APIService", "Secret", "CertificateSigningRequest",
		"StorageClass", "IngressClass", "ClusterIssuer",
	}
	kindRe      = regexp.MustCompile(`\bkind\s*:\s*["']?([A-Za-z]+)["']?`)
	namespaceRe = regexp.MustCompile(`\bnamespace\s*:\s*["']?([a-z0-9][a-z0-9.-]*)["']?`)

	// Settings that give a pod the node: a human writes those.
	hostAccessRe = []*regexp.Regexp{
		regexp.MustCompile(`\bhostPath\s*:`),
		regexp.MustCompile(`\bhost(Network|PID|IPC|Users)\s*:\s*["']?true`),
		regexp.MustCompile(`\bprivileged\s*:\s*["']?true`),
		regexp.MustCompile(`\ballowPrivilegeEscalation\s*:\s*["']?true`),
		regexp.MustCompile(`\badd\s*:\s*\[?[^\]\n]*\b(SYS_ADMIN|NET_ADMIN|SYS_PTRACE|ALL)\b`),
		regexp.MustCompile(`\bautomountServiceAccountToken\s*:\s*["']?true`),
		regexp.MustCompile(`\bserviceAccountName\s*:`),
		regexp.MustCompile(`\bruntimeClassName\s*:`),
	}
)

type policy struct {
	appDirs    []string // top-level directories of the app repo GIDEON may change
	denyNS     []string // namespaces no change may name (platform, familiar's, the forge)
	maxOpenPRs int
}

// checkPath validates a path to change and returns its top-level directory.
func (p *policy) checkPath(raw string) (string, error) { return p.check(raw, false) }

// checkReadPath validates a path to read: the same directories, plus the
// app's notes (.md) and its kustomization, which can be read but not changed.
func (p *policy) checkReadPath(raw string) (string, error) { return p.check(raw, true) }

func (p *policy) check(raw string, read bool) (string, error) {
	if raw == "" || strings.HasPrefix(raw, "/") || strings.Contains(raw, `\`) || path.Clean(raw) != raw {
		return "", mcp.Errorf("path %q must be a clean relative path such as <app>/<file>.yaml", raw)
	}
	parts := strings.Split(raw, "/")
	for _, s := range parts {
		if !segmentRe.MatchString(s) || s == "." || s == ".." {
			return "", mcp.Errorf("path %q has an invalid segment %q", raw, s)
		}
	}
	top := parts[0]
	if strings.HasPrefix(top, "familiar") || slices.Contains(p.denyNS, top) || !slices.Contains(p.appDirs, top) {
		return "", mcp.OutOfScopef("path %q is outside the app directories you may change (%s)", raw, strings.Join(p.appDirs, ", "))
	}
	if len(parts) < 2 {
		return "", mcp.Errorf("path %q is a directory; name a file in it", raw)
	}
	base := parts[len(parts)-1]
	if read {
		if ext := path.Ext(base); ext != ".yaml" && ext != ".yml" && ext != ".md" {
			return "", mcp.Errorf("path %q: only manifests (.yaml, .yml) and notes (.md) can be read", raw)
		}
		return top, nil
	}
	if ext := path.Ext(base); ext != ".yaml" && ext != ".yml" {
		return "", mcp.Errorf("path %q: only .yaml and .yml manifests can be changed", raw)
	}
	if strings.HasPrefix(base, "kustomization.") {
		return "", &mcp.ToolError{Outcome: outcomePolicyDenied,
			Msg: fmt.Sprintf("path %q: kustomization files decide what gets applied (and can pull remote resources); describe the change for Jase instead", raw)}
	}
	return top, nil
}

// checkContent validates the new content of one file against its current
// content. Guardrail kinds are refused outright; namespaces and host access
// are refused only where the change adds them, so an existing deployment that
// already mounts a hostPath can still have its image bumped.
func (p *policy) checkContent(filePath string, old, content []byte) error {
	if len(content) == 0 {
		return mcp.Errorf("%s: empty content; deleting files isn't supported", filePath)
	}
	if len(content) > maxFileBytes {
		return mcp.Errorf("%s: %d bytes is over the %d-byte limit", filePath, len(content), maxFileBytes)
	}
	if !utf8.Valid(content) || bytes.IndexByte(content, 0) >= 0 {
		return mcp.Errorf("%s: content must be UTF-8 text", filePath)
	}
	for _, m := range kindRe.FindAllSubmatch(content, -1) {
		if k := string(m[1]); slices.Contains(guardrailKinds, k) {
			return mcp.OutOfScopef("%s: kind %s is a guardrail or cluster-wide object; changes to it never go through you", filePath, k)
		}
	}
	before := map[string]int{}
	for _, m := range namespaceRe.FindAllSubmatch(old, -1) {
		before[string(m[1])]++
	}
	for _, m := range namespaceRe.FindAllSubmatch(content, -1) {
		ns := string(m[1])
		if before[ns]--; before[ns] >= 0 {
			continue
		}
		if strings.HasPrefix(ns, "familiar") || slices.Contains(p.denyNS, ns) {
			return mcp.OutOfScopef("%s: namespace %s is outside the apps you may change", filePath, ns)
		}
	}
	for _, re := range hostAccessRe {
		if len(re.FindAllIndex(content, -1)) <= len(re.FindAllIndex(old, -1)) {
			continue
		}
		if loc := re.FindIndex(content); loc != nil {
			return &mcp.ToolError{Outcome: outcomePolicyDenied, Msg: fmt.Sprintf(
				"%s: %q gives a pod access to the node or the API; that needs Jase to write it. Describe the change instead",
				filePath, strings.TrimSpace(string(content[loc[0]:loc[1]])))}
		}
	}
	return nil
}

func checkEvidence(ids []string) error {
	if len(ids) == 0 {
		return mcp.Errorf("evidence must list at least one audit ID from your tool calls (the familiar/audit-id in each result's _meta)")
	}
	if len(ids) > 20 {
		return mcp.Errorf("evidence: at most 20 audit IDs")
	}
	for _, id := range ids {
		if !auditIDRe.MatchString(id) {
			return mcp.Errorf("evidence: %q is not an audit ID (16 lowercase hex characters)", id)
		}
	}
	return nil
}

// plain makes model text safe to place inside a fenced block in the PR body:
// no fence can be closed early, so nothing in it renders (links, images, HTML).
func plain(s string, maxLen int) string {
	s = strings.ToValidUTF8(s, "?")
	s = strings.ReplaceAll(s, "```", "'''")
	s = strings.ReplaceAll(s, "~~~", "---")
	if len(s) > maxLen {
		s = s[:maxLen] + "\n[truncated]"
	}
	return s
}

// title makes a one-line PR title.
func title(s string) string {
	s = strings.Join(strings.Fields(strings.ToValidUTF8(s, "?")), " ")
	if len(s) > 100 {
		s = s[:100]
	}
	return s
}

var slugRe = regexp.MustCompile(`[^a-z0-9]+`)

func slug(s string) string {
	s = strings.Trim(slugRe.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if len(s) > 40 {
		s = strings.TrimRight(s[:40], "-")
	}
	if s == "" {
		s = "change"
	}
	return s
}
