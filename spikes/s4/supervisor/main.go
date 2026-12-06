// SPDX-License-Identifier: Apache-2.0

// acp-supervisor is the S4 spike's stand-in for the per-pod supervisor the
// engine desk research proposes (docs/spikes/engine-desk-research.md §5). It
// is spike code, not the real thing: no auth, one client at a time.
//
// It starts an engine as an ACP agent on stdio and:
//   - exposes the ACP stream on one TCP port (newline-delimited JSON-RPC, the
//     same framing as stdio), so a client can detach and reattach without the
//     engine noticing;
//   - appends every message, in both directions, to a JSONL log on the data
//     volume, and replays it on request (_supervisor/replay);
//   - answers a repeated `initialize` from the cached first response, since
//     the engine only sees one connection;
//   - holds session/request_permission requests while no client is attached,
//     re-raises them when one attaches, and answers "cancelled" (deny) after
//     -perm-timeout. -perm-timeout 0 never answers, to see what the engine
//     does on its own.
//
// It exits when the engine exits, so the pod restarts.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

type msg struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  json.RawMessage `json:"error,omitempty"`
}

type pending struct {
	raw   []byte
	timer *time.Timer
}

type sup struct {
	mu          sync.Mutex
	engineIn    io.Writer
	client      net.Conn
	logf        *os.File
	initID      string // client id of the initialize being forwarded
	initResult  json.RawMessage
	perms       map[string]*pending // engine request id -> pending permission
	permTimeout time.Duration
}

func main() {
	listen := flag.String("listen", ":8090", "TCP address for the ACP client")
	logPath := flag.String("log", "/data/acp/events.jsonl", "append-only event log")
	permTimeout := flag.Duration("perm-timeout", 120*time.Second, "deny an unanswered permission request after this long; 0 = never")
	flag.Parse()
	if flag.NArg() == 0 {
		log.Fatal("usage: acp-supervisor [flags] -- engine args...")
	}

	if i := strings.LastIndex(*logPath, "/"); i > 0 {
		if err := os.MkdirAll((*logPath)[:i], 0o700); err != nil {
			log.Fatal(err)
		}
	}
	lf, err := os.OpenFile(*logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		log.Fatal(err)
	}

	cmd := exec.Command(flag.Arg(0), flag.Args()[1:]...)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		log.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		log.Fatal(err)
	}
	s := &sup{engineIn: in, logf: lf, perms: map[string]*pending{}, permTimeout: *permTimeout}
	s.record("supervisor", []byte(fmt.Sprintf(`{"event":"start","engine":%q}`, strings.Join(flag.Args(), " "))))
	if err := cmd.Start(); err != nil {
		log.Fatal(err)
	}

	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	go s.acceptLoop(ln)

	r := bufio.NewReaderSize(out, 1<<20)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			s.fromEngine(line)
		}
		if err != nil {
			break
		}
	}
	werr := cmd.Wait()
	s.record("supervisor", []byte(fmt.Sprintf(`{"event":"engine-exit","err":%q}`, fmt.Sprint(werr))))
	log.Printf("engine exited: %v", werr)
	os.Exit(1)
}

// record appends one line to the event log: time, direction, raw message.
func (s *sup) record(dir string, raw []byte) {
	raw = []byte(strings.TrimSpace(string(raw)))
	if !json.Valid(raw) {
		b, _ := json.Marshal(string(raw))
		raw = b
	}
	line := fmt.Sprintf(`{"t":%q,"dir":%q,"msg":%s}`+"\n", time.Now().UTC().Format(time.RFC3339Nano), dir, raw)
	s.logf.WriteString(line)
}

func (s *sup) toClientLocked(raw []byte) {
	if s.client == nil {
		return
	}
	if _, err := s.client.Write(raw); err != nil {
		log.Printf("client write: %v", err)
		s.client.Close()
		s.client = nil
	}
}

func (s *sup) toEngineLocked(raw []byte) {
	if _, err := s.engineIn.Write(raw); err != nil {
		log.Printf("engine write: %v", err)
	}
}

func (s *sup) fromEngine(line []byte) {
	s.record("agent", line)
	var m msg
	_ = json.Unmarshal(line, &m)
	s.mu.Lock()
	defer s.mu.Unlock()
	id := string(m.ID)
	if m.Method == "" && id != "" && id == s.initID && m.Result != nil {
		s.initResult = m.Result
		s.initID = ""
	}
	if m.Method == "session/request_permission" && id != "" {
		p := &pending{raw: line}
		if s.permTimeout > 0 {
			p.timer = time.AfterFunc(s.permTimeout, func() { s.denyPermission(id) })
		}
		s.perms[id] = p
		if s.client == nil {
			log.Printf("permission request %s held: no client attached", id)
		}
	}
	s.toClientLocked(line)
}

func (s *sup) denyPermission(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.perms[id]; !ok {
		return
	}
	delete(s.perms, id)
	reply := []byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"outcome":{"outcome":"cancelled"}}}`+"\n", id))
	s.record("supervisor", reply)
	s.toEngineLocked(reply)
	log.Printf("permission request %s timed out: answered cancelled", id)
}

func (s *sup) acceptLoop(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			log.Printf("accept: %v", err)
			continue
		}
		s.mu.Lock()
		if s.client != nil {
			s.client.Close() // newest client wins
		}
		s.client = c
		s.record("supervisor", []byte(fmt.Sprintf(`{"event":"client-attach","remote":%q}`, c.RemoteAddr().String())))
		s.mu.Unlock()
		go s.clientLoop(c)
	}
}

func (s *sup) clientLoop(c net.Conn) {
	r := bufio.NewReaderSize(c, 1<<20)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			s.fromClient(c, line)
		}
		if err != nil {
			break
		}
	}
	s.mu.Lock()
	if s.client == c {
		s.client = nil
		s.record("supervisor", []byte(`{"event":"client-detach"}`))
	}
	s.mu.Unlock()
}

func (s *sup) fromClient(c net.Conn, line []byte) {
	s.record("client", line)
	var m msg
	_ = json.Unmarshal(line, &m)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.client != c {
		return
	}
	id := string(m.ID)
	switch {
	case m.Method == "initialize" && s.initResult != nil:
		reply := []byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`+"\n", id, s.initResult))
		s.record("supervisor", reply)
		s.toClientLocked(reply)
		// Re-raise permission requests that were waiting for a client.
		for _, p := range s.perms {
			s.toClientLocked(p.raw)
		}
		return
	case m.Method == "initialize":
		s.initID = id
	case m.Method == "_supervisor/replay":
		s.replayLocked(id)
		return
	case m.Method == "" && id != "":
		if p, ok := s.perms[id]; ok {
			if p.timer != nil {
				p.timer.Stop()
			}
			delete(s.perms, id)
		}
	}
	s.toEngineLocked(line)
}

// replayLocked sends the whole event log to the client as notifications,
// then answers the request with the number of events.
func (s *sup) replayLocked(id string) {
	f, err := os.Open(s.logf.Name())
	if err != nil {
		s.toClientLocked([]byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"error":{"code":-32000,"message":%q}}`+"\n", id, err.Error())))
		return
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 1<<20)
	n := 0
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 1 {
			n++
			s.toClientLocked([]byte(fmt.Sprintf(`{"jsonrpc":"2.0","method":"_supervisor/event","params":%s}`+"\n", strings.TrimSpace(string(line)))))
		}
		if err != nil {
			break
		}
	}
	s.toClientLocked([]byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"events":%d}}`+"\n", id, n)))
}
