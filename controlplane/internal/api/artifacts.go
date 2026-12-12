// SPDX-License-Identifier: Apache-2.0

package api

import (
	"bytes"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"regexp"
	"strings"

	"github.com/runlevel-six/familiar/controlplane/internal/audit"
	"github.com/runlevel-six/familiar/controlplane/internal/controller"
	"github.com/runlevel-six/familiar/controlplane/internal/policy"
)

var DefaultArtifactLimits = controller.ArtifactLimits{MaxBytes: 8 << 20, QuotaBytes: 64 << 20, MaxCount: 1000}

var mediaTypeRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.+-]{0,63}/[a-z0-9][a-z0-9.+-]{0,63}$`)

func (s *Service) limits() controller.ArtifactLimits {
	if s.ArtifactLimits.MaxBytes > 0 {
		return s.ArtifactLimits
	}
	return DefaultArtifactLimits
}

// putArtifact stores the raw request body for the worker's assignment.
// X-Artifact-Class may raise the label above the assignment's; it can't
// lower it.
func (s *Service) putArtifact(w http.ResponseWriter, r *http.Request, wc workerCtx) {
	lim := s.limits()
	mt := "application/octet-stream"
	if ct := r.Header.Get("Content-Type"); ct != "" {
		parsed, _, err := mime.ParseMediaType(ct)
		if err != nil || !mediaTypeRe.MatchString(parsed) {
			fail(w, 400, "invalid media type")
			return
		}
		mt = parsed
	}
	class := r.Header.Get("X-Artifact-Class")
	if class != "" && policy.ClassRank(class) < 0 {
		fail(w, 400, "X-Artifact-Class must be one of "+strings.Join(policy.Classes, ", "))
		return
	}
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(http.MaxBytesReader(w, r.Body, lim.MaxBytes)); err != nil {
		fail(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("artifact over %d bytes", lim.MaxBytes))
		return
	}
	a, err := s.Ctl.PutArtifact(r.Context(), wc.claims.Fence, buf.Bytes(), mt, class, lim)
	switch {
	case errors.Is(err, controller.ErrQuota):
		fail(w, http.StatusInsufficientStorage, "artifact quota for this assignment exceeded")
		return
	case errors.Is(err, controller.ErrFenced):
		fail(w, 409, "execution no longer live")
		return
	case err != nil:
		fail(w, 500, "internal error")
		return
	}
	s.Audit.Emit(audit.Event{Kind: "artifact.stored", Actor: fmt.Sprintf("execution:%d", wc.claims.Fence), Assignment: a.Assignment,
		Resource: a.Digest, Outcome: fmt.Sprintf("class=%s size=%d", a.Class, a.Size)})
	writeJSON(w, 201, map[string]any{"digest": a.Digest, "class": a.Class, "size": a.Size})
}

func (s *Service) getArtifactWorker(w http.ResponseWriter, r *http.Request, wc workerCtx) {
	a, err := s.Ctl.GetArtifact(r.Context(), wc.claims.Assignment, r.PathValue("digest"))
	if err != nil {
		// Another assignment's artifact and a missing one look the same.
		fail(w, 404, "no such artifact")
		return
	}
	w.Header().Set("X-Artifact-Class", a.Class)
	w.Header().Set("X-Artifact-Media-Type", a.MediaType)
	serveBytes(w, a.Content)
}

// serveBytes never lets a browser interpret the content: octet-stream,
// attachment, no sniffing, and a sandboxing CSP in case it is opened anyway.
func serveBytes(w http.ResponseWriter, b []byte) {
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", "attachment")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Length", fmt.Sprint(len(b)))
	w.WriteHeader(200)
	_, _ = w.Write(b)
}

func (s *Service) ownerArtifacts(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/assignments/{id}/artifacts", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		l, err := s.Ctl.ListArtifacts(r.Context(), r.PathValue("id"))
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		writeJSON(w, 200, map[string]any{"artifacts": l})
	}))
	mux.HandleFunc("GET /api/assignments/{id}/artifacts/{digest}", s.owner(func(w http.ResponseWriter, r *http.Request, user string) {
		a, err := s.Ctl.GetArtifact(r.Context(), r.PathValue("id"), r.PathValue("digest"))
		if errors.Is(err, controller.ErrNotFound) {
			fail(w, 404, "no such artifact")
			return
		} else if err != nil {
			fail(w, 500, "internal error")
			return
		}
		s.Audit.Emit(audit.Event{Kind: "artifact.read", Actor: "owner:" + user, Assignment: a.Assignment, Resource: a.Digest, Outcome: "class=" + a.Class})
		w.Header().Set("X-Artifact-Class", a.Class)
		w.Header().Set("X-Artifact-Media-Type", a.MediaType)
		serveBytes(w, a.Content)
	}))
}
