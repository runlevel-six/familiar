// SPDX-License-Identifier: Apache-2.0

package api

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type sse struct {
	event, id string
	data      map[string]any
}

func openEvents(t *testing.T, srv *httptest.Server, path, lastID string) (<-chan sse, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+path, nil)
	req.Header.Set("Remote-User", "owner1")
	if lastID != "" {
		req.Header.Set("Last-Event-ID", lastID)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("events: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	ch := make(chan sse, 64)
	go func() {
		defer close(ch)
		defer resp.Body.Close()
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 1<<16), 1<<20)
		var cur sse
		for sc.Scan() {
			line := sc.Text()
			switch {
			case strings.HasPrefix(line, "event: "):
				cur.event = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "id: "):
				cur.id = strings.TrimPrefix(line, "id: ")
			case strings.HasPrefix(line, "data: "):
				_ = json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &cur.data)
			case line == "" && cur.event != "":
				ch <- cur
				cur = sse{}
			}
		}
	}()
	return ch, cancel
}

// next waits for the next event of a kind, skipping others.
func next(t *testing.T, ch <-chan sse, kind string) sse {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				t.Fatalf("stream ended waiting for %s", kind)
			}
			if ev.event == kind {
				return ev
			}
		case <-timeout:
			t.Fatalf("no %s event", kind)
		}
	}
}

func TestConversationEvents(t *testing.T) {
	e := brokerEnv(t)
	srv := httptest.NewServer(e.owner)
	defer srv.Close()
	w := e.newTalk(t, "ev-1", "app-a", "internal-private")
	ch, stop := openEvents(t, srv, "/api/assignments/ev-1/events", "")
	defer stop()
	if st := next(t, ch, "state"); st.data["state"] != "running" {
		t.Fatalf("first state: %v", st.data)
	}

	// A draft streams, then the final reply replaces it.
	if c, _ := e.w(w, "/w/draft", `{"text":"Thinking about caches"}`); c != 200 {
		t.Fatal("draft", c)
	}
	if d := next(t, ch, "draft"); d.data["text"] != "Thinking about caches" {
		t.Fatalf("draft: %v", d.data)
	}
	if c, _ := e.appendH(w, `{"entries":[{"kind":"assistant","content":{"text":"Use ARC."}}]}`); c != 201 {
		t.Fatal("append", c)
	}
	ent := next(t, ch, "entry")
	if ent.data["kind"] != "assistant" || ent.id == "" {
		t.Fatalf("entry: %+v", ent)
	}
	if d := next(t, ch, "draft"); d.data["text"] != "" {
		t.Fatalf("draft not cleared: %v", d.data)
	}
	e.w(w, "/w/finish", `{"code":"needs_owner"}`)
	if st := next(t, ch, "state"); st.data["state"] != "blocked" {
		t.Fatalf("after finish: %v", st.data)
	}

	// The owner's message arrives as an entry; a reconnect with
	// Last-Event-ID gets only what came after.
	if c, _ := e.do(e.owner, req{"POST", "/api/assignments/ev-1/messages", `{"text":"Why ARC?"}`, e.ownerHdr()}); c != 201 {
		t.Fatal("message", c)
	}
	msg := next(t, ch, "entry")
	if msg.data["kind"] != "user" {
		t.Fatalf("owner entry: %v", msg.data)
	}
	stop()
	ch2, stop2 := openEvents(t, srv, "/api/assignments/ev-1/events", ent.id)
	defer stop2()
	if again := next(t, ch2, "entry"); again.id != msg.id {
		t.Fatalf("resume from %s gave %s, want %s", ent.id, again.id, msg.id)
	}

	// A fenced worker can't post drafts.
	if c, _ := e.w(w, "/w/draft", `{"text":"late"}`); c == 200 {
		t.Fatal("fenced worker posted a draft")
	}
	// Strangers can't follow a conversation.
	req, _ := http.NewRequest("GET", srv.URL+"/api/assignments/ev-1/events", nil)
	if resp, err := srv.Client().Do(req); err != nil || resp.StatusCode != 401 {
		t.Fatalf("unauthenticated stream: %v %v", resp.StatusCode, err)
	}
}

// Document entries (M1.4) name one of the assignment's own artifacts.
func TestDocumentEntries(t *testing.T) {
	e := brokerEnv(t)
	put := func(tok, body string) string {
		rr := e.raw(e.worker, "POST", "/w/artifacts", body, map[string]string{"Authorization": "Bearer " + tok, "Content-Type": "text/markdown; charset=utf-8"})
		if rr.Code != 201 {
			t.Fatalf("put: %d %s", rr.Code, rr.Body.String())
		}
		var m map[string]any
		_ = json.Unmarshal(rr.Body.Bytes(), &m)
		return m["digest"].(string)
	}
	wa := e.newTalk(t, "doc-a", "app-a", "internal-private")
	own := put(wa, "# Scope A")
	e.w(wa, "/w/finish", `{"code":"needs_owner"}`)
	wb := e.newTalk(t, "doc-b", "app-a", "internal-private")
	mine := put(wb, "# Scope B")
	doc := func(digest, kind string) int {
		c, _ := e.appendH(wb, `{"entries":[{"kind":"document","content":{"title":"Scope","kind":"`+kind+`","digest":"`+digest+`"}}]}`)
		return c
	}
	if c := doc(mine, "scope"); c != 201 {
		t.Fatalf("own document: %d", c)
	}
	if c := doc(own, "scope"); c != 400 {
		t.Fatalf("another assignment's artifact as a document: %d", c)
	}
	if c := doc("sha256:"+strings.Repeat("0", 64), "scope"); c != 400 {
		t.Fatalf("unknown digest: %d", c)
	}
	if c := doc(mine, "poem"); c != 400 {
		t.Fatalf("unknown kind: %d", c)
	}
}
