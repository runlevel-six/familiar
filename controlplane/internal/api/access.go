package api

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/runlevel-six/familiar/controlplane/internal/audit"
	"github.com/runlevel-six/familiar/controlplane/internal/controller"
)

// ADR-0025: GIDEON asks to see another project in a conversation; the owner
// decides. The card's text says exactly what approving would and wouldn't
// let it read: the control plane writes it from the policy, not GIDEON.

// accessWorkerRoutes: GIDEON's request (the worker listener).
func (s *Service) accessWorkerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /w/access-requests", s.worker(func(w http.ResponseWriter, r *http.Request, wc workerCtx) {
		var in struct {
			Project string `json:"project"`
			Why     string `json:"why"`
		}
		if !decodeLimit(w, r, &in, 8<<10) {
			return
		}
		if !slices.Contains(s.Policy.Projects(), in.Project) {
			fail(w, 400, "unknown project; the owner's policy lists: "+strings.Join(s.Policy.Projects(), ", "))
			return
		}
		a, err := s.Ctl.Get(r.Context(), wc.claims.Assignment)
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		detail := s.accessDetail(r, a, wc, in.Project)
		id := "ar-" + strings.TrimPrefix(newProposalID(), "tp-")
		switch err := s.Ctl.RequestAccess(r.Context(), wc.claims.Fence, id, in.Project, in.Why, detail); {
		case errors.Is(err, controller.ErrPolicy), errors.Is(err, controller.ErrConflict):
			fail(w, 400, err.Error())
			return
		case errors.Is(err, controller.ErrFenced):
			fail(w, 409, "execution no longer live")
			return
		case err != nil:
			fail(w, 500, "internal error")
			return
		}
		s.Audit.Emit(audit.Event{Kind: "access.requested", Actor: "execution:" + strconv.FormatInt(wc.claims.Fence, 10), Assignment: a.ID, Resource: "project:" + in.Project})
		writeJSON(w, 201, map[string]string{"id": id, "status": "pending: the owner decides", "card": detail})
	}))
}

// accessOwnerRoutes: the owner's list, decisions and removals.
func (s *Service) accessOwnerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/access-requests", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		rs, err := s.Ctl.AccessRequests(r.Context(), r.URL.Query().Get("status"), r.URL.Query().Get("conversation"))
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		writeJSON(w, 200, map[string]any{"requests": rs})
	}))
	// decide records the owner's decision (approved, rejected) or removal.
	record := func(w http.ResponseWriter, r *http.Request, user, st string) {
		id := r.PathValue("id")
		switch err := s.Ctl.DecideAccess(r.Context(), id, st, "owner:"+user); {
		case errors.Is(err, controller.ErrConflict):
			fail(w, 409, "not pending (or, to remove, not approved)")
		case err != nil:
			fail(w, 500, "internal error")
		default:
			s.Audit.Emit(audit.Event{Kind: "access." + st, Actor: "owner:" + user, Resource: "access-request:" + id})
			s.changed(id)
			writeJSON(w, 200, map[string]string{"status": st})
		}
	}
	mux.HandleFunc("POST /api/access-requests/{id}/decide", s.owner(func(w http.ResponseWriter, r *http.Request, user string) {
		var in struct {
			Approve *bool `json:"approve"`
		}
		if !decode(w, r, &in) {
			return
		}
		if in.Approve == nil {
			fail(w, 400, `body: {"approve": true|false}`)
			return
		}
		record(w, r, user, map[bool]string{true: "approved", false: "rejected"}[*in.Approve])
	}))
	mux.HandleFunc("POST /api/access-requests/{id}/remove", s.owner(func(w http.ResponseWriter, r *http.Request, user string) {
		var in struct{}
		if !decode(w, r, &in) {
			return
		}
		record(w, r, user, "removed")
	}))
}

// accessDetail: what approving would let this conversation read, and what it
// still couldn't, with the reason. Decided as the other project's reads
// would be, at the conversation's class.
func (s *Service) accessDetail(r *http.Request, a controller.Assignment, wc workerCtx, project string) string {
	var yes, no []string
	for _, pr := range s.projectRepos(project) {
		pr.Project = project
		if ok, why := s.readableHere(a, wc, pr); ok {
			yes = append(yes, pr.ID)
		} else {
			no = append(no, pr.ID+" ("+why+")")
		}
	}
	notes := 0
	if ks, err := s.Ctl.KnowledgeContext(r.Context(), project, a.ContextClass); err == nil {
		for _, k := range ks {
			if k.Status == "accepted" && k.Project == project {
				notes++
			}
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Approving lets GIDEON read, in this conversation only, until it ends:")
	if len(yes) > 0 {
		fmt.Fprintf(&b, "\n- repositories: %s", strings.Join(yes, ", "))
	}
	fmt.Fprintf(&b, "\n- %d confirmed note%s of %s", notes, map[bool]string{true: "", false: "s"}[notes == 1], project)
	if len(no) > 0 {
		fmt.Fprintf(&b, "\nIt still couldn't read: %s.", strings.Join(no, "; "))
	}
	b.WriteString("\nReading a repository of a higher data class raises this conversation's class, as with its own project.")
	return b.String()
}
