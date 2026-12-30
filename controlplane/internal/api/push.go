package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/runlevel-six/familiar/controlplane/internal/audit"
	"github.com/runlevel-six/familiar/controlplane/internal/controller"
	"github.com/runlevel-six/familiar/controlplane/internal/push"
)

// Phone notifications (ADR-0023 §6, owner: Web Push). A notice carries no
// content: the device asks GET /api/push/latest, after sign-in, what to show,
// and that answer holds counts only. Notices are for two things: something
// needs the owner, or the owner's work finished or stopped.

func (s *Service) pushRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/push/key", s.owner(func(w http.ResponseWriter, _ *http.Request, _ string) {
		if s.Push == nil {
			fail(w, 501, "notifications aren't set up on this site (no push key)")
			return
		}
		writeJSON(w, 200, map[string]string{"key": s.Push.PublicKey()})
	}))
	mux.HandleFunc("POST /api/push/subscribe", s.owner(func(w http.ResponseWriter, r *http.Request, user string) {
		var in struct {
			Endpoint string `json:"endpoint"`
			Label    string `json:"label"`
		}
		if !decode(w, r, &in) {
			return
		}
		switch {
		case s.Push == nil:
			fail(w, 501, "notifications aren't set up on this site (no push key)")
			return
		case !push.ValidEndpoint(in.Endpoint):
			fail(w, 400, "endpoint must be an https URL on a known push service")
			return
		}
		if len(in.Label) > 80 {
			in.Label = in.Label[:80]
		}
		if err := s.Ctl.SavePushSubscription(r.Context(), in.Endpoint, in.Label); err != nil {
			fail(w, 500, "internal error")
			return
		}
		s.Audit.Emit(audit.Event{Kind: "push.subscribed", Actor: "owner:" + user, Outcome: in.Label})
		w.WriteHeader(204)
	}))
	mux.HandleFunc("POST /api/push/unsubscribe", s.owner(func(w http.ResponseWriter, r *http.Request, user string) {
		var in struct {
			Endpoint string `json:"endpoint"`
		}
		if !decode(w, r, &in) {
			return
		}
		if err := s.Ctl.DeletePushSubscription(r.Context(), in.Endpoint); err != nil {
			fail(w, 500, "internal error")
			return
		}
		s.Audit.Emit(audit.Event{Kind: "push.unsubscribed", Actor: "owner:" + user})
		w.WriteHeader(204)
	}))
	// What a notice shows: counts only, fetched by the device after sign-in.
	mux.HandleFunc("GET /api/push/latest", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		items, err := s.Ctl.PushItems(r.Context())
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		writeJSON(w, 200, noticeText(items))
	}))
}

// noticeText: the words of a notice, from what is current. Counts only.
func noticeText(items []controller.PushItem) map[string]string {
	needs, ended, failed := 0, 0, 0
	for _, it := range items {
		switch {
		case it.Needs:
			needs++
		case it.Failed:
			failed++
		default:
			ended++
		}
	}
	switch {
	case needs > 0:
		return map[string]string{"title": "GIDEON needs you", "body": plural(needs, "thing waits", "things wait") + " for you.", "url": "/app/#home"}
	case failed > 0:
		return map[string]string{"title": "Scheduled work failed", "body": plural(failed, "scheduled run", "scheduled runs") + " failed today and left no report.", "url": "/app/#scheduled"}
	case ended > 0:
		return map[string]string{"title": "Work finished", "body": plural(ended, "build", "builds") + " ended today. Nothing needs you.", "url": "/app/#home"}
	}
	return map[string]string{"title": "GIDEON", "body": "Nothing needs you right now.", "url": "/app/#home"}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprint(n) + " " + many
}

// PushTick sends one notice to each subscribed device if something new needs
// the owner, or their work finished or stopped, since the last tick. It is
// called on a timer; a device the push service has forgotten is removed.
func (s *Service) PushTick(ctx context.Context) error {
	if s.Push == nil {
		return nil
	}
	items, err := s.Ctl.PushItems(ctx)
	if err != nil {
		return err
	}
	fresh, err := s.Ctl.TakeNewPushItems(ctx, items)
	if err != nil || len(fresh) == 0 {
		return err
	}
	urgency := "normal"
	for _, it := range fresh {
		if it.Needs {
			urgency = "high"
		}
	}
	subs, err := s.Ctl.PushSubscriptions(ctx)
	if err != nil {
		return err
	}
	var errs []string
	for _, ep := range subs {
		switch err := s.Push.Send(ctx, ep, urgency, "familiar"); {
		case errors.Is(err, push.ErrGone):
			_ = s.Ctl.DeletePushSubscription(ctx, ep)
			s.Audit.Emit(audit.Event{Kind: "push.gone", Actor: "control-plane"})
		case err != nil:
			errs = append(errs, err.Error())
		default:
			_ = s.Ctl.PushOK(ctx, ep)
		}
	}
	s.Audit.Emit(audit.Event{Kind: "push.sent", Actor: "control-plane", Outcome: fmt.Sprintf("%d new, %d devices, %d errors", len(fresh), len(subs), len(errs))})
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}
