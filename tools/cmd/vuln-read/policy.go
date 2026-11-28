// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/runlevel-six/familiar/tools/internal/kube"
)

// The vuln-policy ConfigMap (design §6.1) holds decisions a person has
// made about findings, so the daily report stops repeating them:
//
//   - app_login: Ingresses whose app requires its own sign-in (a media server
//     with its own accounts), which no annotation can show. Their routes count as
//     internet_login instead of internet_no_login.
//   - accepted: single findings (namespace, workload, container and ID)
//     accepted until a date, with the reason, and optionally only while the
//     container runs one image.
//
// It is written by the cluster's owner and read here; familiar can't write
// it (the agent reads untrusted text all day, so it must never be able to
// silence a finding). Nothing is applied silently: accepted findings are
// listed, expired or mismatched acceptances bring the finding back with
// the reason, and entries that match nothing are reported so they get
// removed.
const PolicyKey = "policy.json"

// maxAcceptDays bounds an acceptance: a decision gets looked at again at
// least yearly.
const maxAcceptDays = 366

type policyFile struct {
	Format   int          `json:"format"`
	AppLogin []appLogin   `json:"app_login"`
	Accepted []acceptance `json:"accepted"`
}

type appLogin struct {
	Namespace string `json:"namespace"`
	Ingress   string `json:"ingress"`
	Reason    string `json:"reason"`
}

type acceptance struct {
	Namespace string `json:"namespace"`
	Workload  string `json:"workload"`
	Container string `json:"container"`
	ID        string `json:"id"`
	// Image, when set, limits the acceptance to that image as vuln-read
	// names it (repository:tag or repository@digest).
	Image   string `json:"image,omitempty"`
	Reason  string `json:"reason"`
	Expires string `json:"expires"`
	expires time.Time
}

func (a acceptance) key() string {
	return a.Namespace + "/" + a.Workload + "/" + a.Container + "/" + a.ID
}

// policyStatus is said in every priority_findings result.
type policyStatus struct {
	// Status is ok, missing (no ConfigMap or no policy.json), unreadable,
	// invalid (didn't decode: nothing applied) or not_configured.
	Status   string `json:"status"`
	AppLogin int    `json:"app_login_entries"`
	Accepted int    `json:"accepted_entries"`
	// Entries skipped because they failed validation, by position.
	InvalidEntries []string `json:"invalid_entries,omitempty"`
}

type policy struct {
	status   policyStatus
	appLogin map[string]string // namespace/ingress -> reason
	accepted []acceptance
}

// loadPolicy reads the vuln-policy ConfigMap. Failures are reported in the
// status and never fatal; with no usable policy nothing is accepted.
func (ix *index) loadPolicy(ctx context.Context) policy {
	if ix.policyPath == "" {
		return policy{status: policyStatus{Status: "not_configured"}}
	}
	var cm struct {
		Data map[string]string `json:"data"`
	}
	if err := ix.g.Get(ctx, ix.policyPath, &cm); err != nil {
		if errors.Is(err, kube.ErrNotFound) {
			return policy{status: policyStatus{Status: "missing"}}
		}
		return policy{status: policyStatus{Status: "unreadable"}}
	}
	raw, ok := cm.Data[PolicyKey]
	if !ok || strings.TrimSpace(raw) == "" {
		return policy{status: policyStatus{Status: "missing"}}
	}
	return parsePolicy([]byte(raw), ix.now())
}

func parsePolicy(raw []byte, now time.Time) policy {
	var f policyFile
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil || f.Format != 1 {
		return policy{status: policyStatus{Status: "invalid"}}
	}
	p := policy{status: policyStatus{Status: "ok"}, appLogin: map[string]string{}}
	bad := func(what string, i int, why string) {
		p.status.InvalidEntries = append(p.status.InvalidEntries, what+"["+strconv.Itoa(i)+"]: "+why)
	}
	for i, a := range f.AppLogin {
		switch {
		case !reNamespace.MatchString(a.Namespace) || hiddenNamespace(a.Namespace):
			bad("app_login", i, "invalid namespace")
		case !reObjectName.MatchString(a.Ingress):
			bad("app_login", i, "invalid ingress name")
		case !validReason(a.Reason):
			bad("app_login", i, "reason must be 1 to 300 printable characters")
		default:
			p.appLogin[a.Namespace+"/"+a.Ingress] = a.Reason
		}
	}
	seen := map[string]bool{}
	for i, a := range f.Accepted {
		exp, err := time.Parse("2006-01-02", a.Expires)
		switch {
		case !reNamespace.MatchString(a.Namespace) || hiddenNamespace(a.Namespace):
			bad("accepted", i, "invalid namespace")
		case !reWorkload.MatchString(a.Workload) || !strings.Contains(a.Workload, "/"):
			bad("accepted", i, "workload must be kind/name, as priority_findings names it")
		case a.Container == "" || clean(a.Container, reToken, 63) != a.Container:
			bad("accepted", i, "invalid container")
		case !reID.MatchString(a.ID):
			bad("accepted", i, "invalid vulnerability ID")
		case a.Image != "" && clean(a.Image, rePackage, 200) != a.Image:
			bad("accepted", i, "invalid image")
		case !validReason(a.Reason):
			bad("accepted", i, "reason must be 1 to 300 printable characters")
		case err != nil:
			bad("accepted", i, "expires must be YYYY-MM-DD")
		case exp.Sub(now) > maxAcceptDays*24*time.Hour:
			bad("accepted", i, "expires more than a year out")
		case seen[a.key()]:
			bad("accepted", i, "duplicate of an earlier entry")
		default:
			seen[a.key()] = true
			a.expires = exp.Add(24 * time.Hour) // through the end of that day, UTC
			p.accepted = append(p.accepted, a)
		}
	}
	p.status.AppLogin, p.status.Accepted = len(p.appLogin), len(p.accepted)
	return p
}

var reObjectName = reWorkload // a DNS subdomain name, as workload names are

func validReason(s string) bool {
	if s == "" || len(s) > 300 {
		return false
	}
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// acceptedFinding is a finding left out of the tiers because it is accepted.
type acceptedFinding struct {
	Tier      string `json:"tier_if_not_accepted"`
	Namespace string `json:"namespace"`
	Workload  string `json:"workload"`
	Container string `json:"container"`
	ID        string `json:"id"`
	Package   string `json:"package"`
	Image     string `json:"image"`
	Reason    string `json:"reason"`
	Expires   string `json:"expires"`
}

// acceptanceFor returns the acceptance covering one finding, if any is
// active, and otherwise why a matching one doesn't apply ("" if none
// matches at all).
func (p policy) acceptanceFor(t target, id string, now time.Time) (*acceptance, string) {
	for i := range p.accepted {
		a := &p.accepted[i]
		if a.Namespace != t.Namespace || a.Workload != t.Workload || a.Container != t.Container || a.ID != id {
			continue
		}
		if !now.Before(a.expires) {
			return nil, "acceptance expired " + a.Expires
		}
		if a.Image != "" && a.Image != t.Image {
			return nil, "acceptance was for image " + a.Image + "; now " + t.Image
		}
		return a, ""
	}
	return nil, ""
}
