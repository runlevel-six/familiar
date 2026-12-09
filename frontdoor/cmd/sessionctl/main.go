// SPDX-License-Identifier: Apache-2.0

// sessionctl is a command-line client of the session supervisor, shipped in
// the session image for tests and debugging with `kubectl exec` (port-forward
// can't reach a Kata pod). It grew from the S4 spike's acpc. Every
// connection starts with _supervisor/hello: the pod's secret from
// -token-file and, when set, the session's work token (-work-token or
// $WORK_TOKEN).
//
//	sessionctl [flags] init
//	sessionctl [flags] status             what the supervisor says about itself
//	sessionctl [flags] new                -> prints the session id
//	sessionctl [flags] prompt -s ID "text"  streams updates until the turn ends
//	sessionctl [flags] load -s ID         session/load; counts replayed updates
//	sessionctl [flags] attach             re-initialize and listen (-wait)
//	sessionctl [flags] cancel -s ID
//	sessionctl [flags] replay             the supervisor's event log
//	sessionctl [flags] raw METHOD 'JSON params'
//
// -perm decides how session/request_permission is answered: allow, always
// (to see the supervisor refuse it), deny, cancel, or ignore (never answer).
// -detach N closes the connection N seconds into a prompt, mid-turn.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"os"
	"strings"
	"time"
)

var (
	addr      = flag.String("addr", "127.0.0.1:8090", "supervisor address")
	sid       = flag.String("s", "", "session id")
	cwd       = flag.String("cwd", "/data/work", "session working directory (absolute)")
	perm      = flag.String("perm", "allow", "permission answer: allow, always, deny, cancel, ignore")
	detach    = flag.Duration("detach", 0, "close the connection this long into a prompt")
	wait      = flag.Duration("wait", 30*time.Second, "how long attach listens")
	verbose   = flag.Bool("v", false, "print raw JSON")
	timeout   = flag.Duration("timeout", 10*time.Minute, "give up on a request after this long")
	tokenFile = flag.String("token-file", "/secrets/client/token", "the pod's client secret")
	workToken = flag.String("work-token", os.Getenv("WORK_TOKEN"), "the session's work token (default $WORK_TOKEN; the image has no env binary for kubectl exec)")
)

type msg struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   json.RawMessage `json:"error,omitempty"`
}

type client struct {
	c       net.Conn
	r       *bufio.Reader
	next    int
	start   time.Time
	updates int
}

func main() {
	flag.Parse()
	if flag.NArg() == 0 {
		flag.Usage()
		os.Exit(2)
	}
	c, err := net.Dial("tcp", *addr)
	if err != nil {
		fatal(err)
	}
	cl := &client{c: c, r: bufio.NewReaderSize(c, 1<<20), start: time.Now()}
	args := flag.Args()
	// Only the commands that run or follow a turn answer approvals: the
	// supervisor re-raises pending ones to every client that attaches, and a
	// status check must not approve a write by accident.
	switch args[0] {
	case "prompt", "load", "attach":
	default:
		*perm = "ignore"
	}
	tok, err := os.ReadFile(*tokenFile)
	if err != nil {
		fatal(err)
	}
	hello := cl.call("_supervisor/hello", map[string]string{"token": strings.TrimSpace(string(tok)), "workToken": *workToken})
	if args[0] == "status" {
		fmt.Println(pretty(hello))
		fmt.Println(pretty(cl.call("_supervisor/status", map[string]any{})))
		return
	}
	if args[0] != "replay" {
		res := cl.call("initialize", map[string]any{
			"protocolVersion": 1,
			"clientCapabilities": map[string]any{
				"fs":       map[string]bool{"readTextFile": false, "writeTextFile": false},
				"terminal": false,
			},
			"clientInfo": map[string]string{"name": "sessionctl", "version": "0.1"},
		})
		if args[0] == "init" {
			fmt.Println(pretty(res))
			return
		}
	}
	mcp := json.RawMessage("[]") // the supervisor decides the MCP servers
	switch args[0] {
	case "new":
		res := cl.call("session/new", map[string]any{"cwd": *cwd, "mcpServers": mcp})
		var r struct {
			SessionID string `json:"sessionId"`
		}
		json.Unmarshal(res, &r)
		if *verbose {
			fmt.Fprintln(os.Stderr, pretty(res))
		}
		fmt.Println(r.SessionID)
	case "prompt":
		need(*sid != "" && len(args) == 2, "prompt -s ID TEXT")
		if *detach > 0 {
			time.AfterFunc(*detach, func() {
				cl.logf("DETACH (closing connection mid-turn)")
				c.Close()
				os.Exit(0)
			})
		}
		res := cl.call("session/prompt", map[string]any{
			"sessionId": *sid,
			"prompt":    []any{map[string]string{"type": "text", "text": args[1]}},
		})
		cl.logf("TURN END %s", compact(res))
	case "load":
		need(*sid != "", "load -s ID")
		res := cl.call("session/load", map[string]any{"sessionId": *sid, "cwd": *cwd, "mcpServers": mcp})
		cl.logf("LOAD done: %d updates replayed; result %s", cl.updates, compact(res))
	case "attach":
		cl.logf("attached; listening %s", *wait)
		c.SetReadDeadline(time.Now().Add(*wait))
		for {
			m, err := cl.read()
			if err != nil {
				cl.logf("stop: %v", err)
				return
			}
			cl.handle(m)
		}
	case "cancel":
		need(*sid != "", "cancel -s ID")
		cl.send(msg{JSONRPC: "2.0", Method: "session/cancel", Params: mustJSON(map[string]string{"sessionId": *sid})})
		cl.logf("cancel sent")
		time.Sleep(2 * time.Second)
	case "replay":
		res := cl.call("_supervisor/replay", map[string]any{})
		cl.logf("replay: %s", compact(res))
	case "raw":
		need(len(args) == 3, "raw METHOD JSON")
		fmt.Println(pretty(cl.call(args[1], json.RawMessage(args[2]))))
	default:
		fatal(fmt.Errorf("unknown command %q", args[0]))
	}
}

func (cl *client) logf(f string, a ...any) {
	fmt.Fprintf(os.Stderr, "[%6.1fs] %s\n", time.Since(cl.start).Seconds(), fmt.Sprintf(f, a...))
}

func (cl *client) send(m msg) {
	b, _ := json.Marshal(m)
	if *verbose {
		cl.logf(">> %s", b)
	}
	if _, err := cl.c.Write(append(b, '\n')); err != nil {
		fatal(err)
	}
}

func (cl *client) read() (msg, error) {
	line, err := cl.r.ReadBytes('\n')
	if err != nil {
		return msg{}, err
	}
	if *verbose {
		cl.logf("<< %s", strings.TrimSpace(string(line)))
	}
	var m msg
	if err := json.Unmarshal(line, &m); err != nil {
		cl.logf("bad line: %s", line)
	}
	return m, nil
}

// call sends a request and handles everything that arrives until its response.
func (cl *client) call(method string, params any) json.RawMessage {
	cl.next++
	id := json.RawMessage(fmt.Sprint(cl.next))
	cl.send(msg{JSONRPC: "2.0", ID: id, Method: method, Params: mustJSON(params)})
	cl.c.SetReadDeadline(time.Now().Add(*timeout))
	for {
		m, err := cl.read()
		if err != nil {
			fatal(fmt.Errorf("%s: %w", method, err))
		}
		if m.Method == "" && string(m.ID) == string(id) {
			if m.Error != nil {
				cl.logf("ERROR from %s: %s", method, compact(m.Error))
				os.Exit(1)
			}
			return m.Result
		}
		cl.handle(m)
	}
}

func (cl *client) handle(m msg) {
	switch m.Method {
	case "session/update":
		cl.updates++
		var p struct {
			Update map[string]any `json:"update"`
		}
		json.Unmarshal(m.Params, &p)
		kind, _ := p.Update["sessionUpdate"].(string)
		switch kind {
		case "agent_message_chunk", "user_message_chunk", "agent_thought_chunk":
			if c, ok := p.Update["content"].(map[string]any); ok {
				t, _ := c["text"].(string)
				fmt.Fprintf(os.Stdout, "%s", t)
				if kind != "agent_message_chunk" {
					fmt.Fprintf(os.Stdout, " ‹%s›\n", kind)
				}
			}
		case "tool_call", "tool_call_update":
			fmt.Fprintln(os.Stdout)
			cl.logf("%s id=%v title=%v status=%v kind=%v", kind, p.Update["toolCallId"], p.Update["title"], p.Update["status"], p.Update["kind"])
		default:
			cl.logf("update %s %s", kind, trunc(compact(m.Params), 200))
		}
	case "session/request_permission":
		cl.logf("PERMISSION REQUEST id=%s %s", m.ID, trunc(compact(m.Params), 400))
		cl.answerPermission(m)
	case "_supervisor/event":
		fmt.Println(string(m.Params))
	case "":
		cl.logf("unmatched response %s", trunc(compact(mustJSON(m)), 200))
	default:
		cl.logf("agent request/notification %s %s", m.Method, trunc(compact(m.Params), 300))
		if m.ID != nil {
			cl.send(msg{JSONRPC: "2.0", ID: m.ID, Error: json.RawMessage(`{"code":-32601,"message":"acpc: not supported"}`)})
		}
	}
}

func (cl *client) answerPermission(m msg) {
	var p struct {
		Options []struct {
			OptionID string `json:"optionId"`
			Kind     string `json:"kind"`
		} `json:"options"`
	}
	json.Unmarshal(m.Params, &p)
	pick := func(kinds ...string) string {
		for _, k := range kinds {
			for _, o := range p.Options {
				if o.Kind == k {
					return o.OptionID
				}
			}
		}
		return ""
	}
	var outcome any
	switch *perm {
	case "ignore":
		cl.logf("not answering (-perm ignore)")
		return
	case "allow":
		outcome = map[string]string{"outcome": "selected", "optionId": pick("allow_once", "allow_always")}
	case "always":
		outcome = map[string]string{"outcome": "selected", "optionId": pick("allow_always")}
	case "deny":
		outcome = map[string]string{"outcome": "selected", "optionId": pick("reject_once", "reject_always")}
	default:
		outcome = map[string]string{"outcome": "cancelled"}
	}
	cl.logf("answering %s: %s", *perm, compact(mustJSON(outcome)))
	cl.send(msg{JSONRPC: "2.0", ID: m.ID, Result: mustJSON(map[string]any{"outcome": outcome})})
}

func mustJSON(v any) json.RawMessage {
	if r, ok := v.(json.RawMessage); ok {
		return r
	}
	b, err := json.Marshal(v)
	if err != nil {
		fatal(err)
	}
	return b
}

func compact(r json.RawMessage) string { return strings.Join(strings.Fields(string(r)), " ") }

func pretty(r json.RawMessage) string {
	var v any
	if json.Unmarshal(r, &v) != nil {
		return string(r)
	}
	b, _ := json.MarshalIndent(v, "", "  ")
	return string(b)
}

func trunc(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

func need(ok bool, usage string) {
	if !ok {
		fatal(fmt.Errorf("usage: acpc %s", usage))
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "acpc:", err)
	os.Exit(1)
}
