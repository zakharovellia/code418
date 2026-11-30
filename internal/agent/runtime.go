package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"code418/internal/llm"
	"code418/internal/mcp"
	"code418/internal/secrets"
)

type Agent struct {
	init       Init
	provider   llm.Provider
	out        *json.Encoder
	outMu      sync.Mutex
	replies    map[string]chan In
	repMu      sync.Mutex
	steer      chan string
	aborted    chan struct{}
	secretVals map[string]string
	spent      float64
	jsonl      *os.File
	tools      map[string]Tool // registry of this session: built-ins + plugin tools
	defs       []llm.Tool
	clients    []*mcp.Client
}

// line types in the session JSONL: a message, results gathered before a hibernation, or an operator steer.
type record struct {
	Msg     *llm.Msg    `json:"msg,omitempty"`
	Pending []llm.Block `json:"pending,omitempty"`
	Steer   string      `json:"steer,omitempty"`
}

func (a *Agent) send(o Out) {
	a.outMu.Lock()
	defer a.outMu.Unlock()
	_ = a.out.Encode(o)
}

func (a *Agent) log(kind, text string) { a.send(Out{T: "log", Kind: kind, Text: text}) }

// errAborted is returned when the core asks the agent to stop while a call is in flight.
var errAborted = errors.New("aborted")

// call runs a core-side tool and waits for the reply.
func (a *Agent) call(name string, input json.RawMessage) (In, error) {
	id := fmt.Sprintf("c%d", time.Now().UnixNano())
	ch := make(chan In, 1)
	a.repMu.Lock()
	a.replies[id] = ch
	a.repMu.Unlock()
	a.send(Out{T: "call", ID: id, Name: name, Input: input})
	select {
	case r := <-ch:
		if r.Error != "" {
			return r, fmt.Errorf("%s", r.Error)
		}
		return r, nil
	case <-a.aborted:
		return In{}, errAborted
	}
}

func (a *Agent) secretEnv(names []string) (map[string]string, error) {
	b, _ := json.Marshal(map[string]any{"names": names})
	r, err := a.call("secret_env", b)
	return r.Env, err
}

// Main is the entry point of `code418 agent`.
func Main(stdin io.Reader, stdout io.Writer) int {
	a := &Agent{out: json.NewEncoder(stdout), replies: map[string]chan In{}, steer: make(chan string, 16), aborted: make(chan struct{}), secretVals: map[string]string{}}
	sc := bufio.NewScanner(stdin)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	if !sc.Scan() {
		return 2
	}
	if err := json.Unmarshal(sc.Bytes(), &a.init); err != nil {
		fmt.Fprintln(os.Stderr, "bad init:", err)
		return 2
	}
	go func() { // reader: replies, steering, abort
		for sc.Scan() {
			var in In
			if json.Unmarshal(sc.Bytes(), &in) != nil {
				continue
			}
			switch in.T {
			case "reply":
				a.repMu.Lock()
				if ch := a.replies[in.ID]; ch != nil {
					ch <- in
					delete(a.replies, in.ID)
				}
				a.repMu.Unlock()
			case "steer":
				a.steer <- in.Text
			case "abort":
				close(a.aborted)
				return
			}
		}
		select { // core went away: stop
		case <-a.aborted:
		default:
			close(a.aborted)
		}
	}()
	go func() {
		t := time.NewTicker(5 * time.Second)
		for range t.C {
			a.send(Out{T: "hb"})
		}
	}()
	status := a.run()
	a.send(Out{T: "exit", Status: status})
	return 0
}

func (a *Agent) appendRecord(r record) {
	b, _ := json.Marshal(r)
	_, _ = a.jsonl.Write(append(b, '\n'))
}

func loadSession(path string) ([]llm.Msg, []llm.Block, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	var msgs []llm.Msg
	var pending []llm.Block
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var r record
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			continue
		}
		switch {
		case r.Msg != nil:
			msgs = append(msgs, *r.Msg)
			pending = nil
		case r.Steer != "":
			msgs = appendSteer(msgs, r.Steer)
		default:
			pending = r.Pending
		}
	}
	return msgs, pending, sc.Err()
}

// appendSteer puts an operator message after the last turn, reusing the trailing user message when there is one.
func appendSteer(msgs []llm.Msg, text string) []llm.Msg {
	block := llm.Block{Type: "text", Text: "[operator] " + text}
	if n := len(msgs); n > 0 && msgs[n-1].Role == "user" {
		msgs[n-1].Content = append(msgs[n-1].Content, block)
		return msgs
	}
	return append(msgs, llm.Msg{Role: "user", Content: []llm.Block{block}})
}

func short(raw json.RawMessage) string {
	s := string(raw)
	if len(s) > 160 {
		s = s[:160] + "…"
	}
	return s
}

func (a *Agent) run() string {
	var err error
	if a.provider, err = llm.New(a.init.Spec); err != nil {
		a.log("error", err.Error())
		return "failed"
	}
	var msgs []llm.Msg
	if a.init.Resume {
		var pending []llm.Block
		if msgs, pending, err = loadSession(a.init.JSONL); err != nil {
			a.log("error", "resume: "+err.Error())
			return "failed"
		}
		// Close the dangling tool calls of the last assistant turn: results gathered before hibernation,
		// the answer from the human, and "not executed" for anything after it.
		if n := len(msgs); n > 0 && msgs[n-1].Role == "assistant" {
			have := map[string]llm.Block{}
			for _, b := range pending {
				have[b.ToolUseID] = b
			}
			if a.init.ResumeResult != nil {
				have[a.init.ResumeResult.ToolUseID] = *a.init.ResumeResult
			}
			var res []llm.Block
			for _, b := range msgs[n-1].Content {
				if b.Type != "tool_use" {
					continue
				}
				if r, ok := have[b.ID]; ok {
					res = append(res, r)
				} else {
					res = append(res, llm.Block{Type: "tool_result", ToolUseID: b.ID, Content: "not executed: the session was paused; call again if still needed", IsError: true})
				}
			}
			if len(res) > 0 {
				msgs = append(msgs, llm.Msg{Role: "user", Content: res})
			}
		}
		a.log("state", "resumed from "+a.init.JSONL)
	} else {
		msgs = []llm.Msg{{Role: "user", Content: []llm.Block{{Type: "text", Text: a.init.Brief}}}}
	}
	if a.jsonl, err = os.OpenFile(a.init.JSONL, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600); err != nil {
		a.log("error", err.Error())
		return "failed"
	}
	defer a.jsonl.Close()
	for i := range msgs { // rewrite the file so it is a clean history again
		a.appendRecord(record{Msg: &msgs[i]})
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { <-a.aborted; cancel() }()

	a.setupTools(ctx)
	defer func() {
		for _, c := range a.clients {
			c.Close()
		}
	}()
	nudges := 0
	for step := 0; step < a.init.MaxSteps; step++ {
		select {
		case <-a.aborted:
			return "aborted"
		default:
		}
		a.drainSteer(&msgs)
		if a.init.BudgetUSD > 0 && a.spent >= a.init.BudgetUSD {
			b, _ := json.Marshal(map[string]any{"spent_usd": a.spent})
			if r, err := a.call("budget_exceeded", b); err == nil && r.Hibernate {
				return "hibernated"
			}
			return "failed"
		}
		resp, err := a.provider.Chat(ctx, llm.Request{Model: a.init.Model, System: a.init.System, Messages: msgs, Tools: a.defs, Params: a.init.Params, Window: a.init.Window})
		if err != nil {
			if ctx.Err() != nil {
				return "aborted"
			}
			a.log("error", err.Error())
			return "failed"
		}
		cost := (float64(resp.In)*a.init.Price[0] + float64(resp.Out)*a.init.Price[1]) / 1e6
		a.spent += cost
		a.send(Out{T: "usage", In: resp.In, OutTok: resp.Out, Cost: cost})
		if len(resp.Content) == 0 {
			// Reasoning models spend output tokens on hidden thinking; when max_tokens runs out first,
			// the call succeeds with no content. Name the cause instead of leaving an empty line.
			a.log("hint", fmt.Sprintf("empty response: finish_reason=%s reasoning=%d chars, in=%d out=%d tokens; asking the model to continue", resp.Stop, resp.Reasoning, resp.In, resp.Out))
			resp.Content = []llm.Block{{Type: "text", Text: "(empty response)"}}
		}
		msgs = append(msgs, llm.Msg{Role: "assistant", Content: resp.Content})
		a.appendRecord(record{Msg: &msgs[len(msgs)-1]})

		var results []llm.Block
		var calls int
		for _, b := range resp.Content {
			if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
				a.log("text", b.Text)
			}
			if b.Type != "tool_use" {
				continue
			}
			calls++
			a.log("tool", b.Name+" "+short(b.Input))
			res, status := a.exec(ctx, b)
			if status != "" { // finish, hibernation or abort
				if status == "hibernated" {
					a.appendRecord(record{Pending: results})
				}
				return status
			}
			results = append(results, res)
		}
		if calls == 0 {
			// Count a run of empty responses, not the session total: weak models return no content
			// now and then even in a healthy long session, and only a streak means the model is stuck.
			if nudges++; nudges > 3 {
				a.log("error", fmt.Sprintf("model stopped calling tools: %d responses in a row without a tool call", nudges))
				return "failed"
			}
			msgs = append(msgs, llm.Msg{Role: "user", Content: []llm.Block{{Type: "text", Text: "Continue with your tools. When the work is complete, call finish."}}})
		} else {
			nudges = 0
			msgs = append(msgs, llm.Msg{Role: "user", Content: results})
		}
		a.appendRecord(record{Msg: &msgs[len(msgs)-1]})
	}
	a.log("error", fmt.Sprintf("step limit %d reached", a.init.MaxSteps))
	return "failed"
}

// drainSteer adds operator messages to the next user turn (after tool results, which must come first).
// Each steer is written to the session file immediately: a hibernation on this same step would otherwise lose it.
func (a *Agent) drainSteer(msgs *[]llm.Msg) {
	for {
		select {
		case t := <-a.steer:
			a.log("steer", t)
			*msgs = appendSteer(*msgs, t)
			a.appendRecord(record{Steer: t})
		default:
			return
		}
	}
}

// exec runs one tool call. A non-empty status ends the session.
func (a *Agent) exec(ctx context.Context, b llm.Block) (llm.Block, string) {
	res := llm.Block{Type: "tool_result", ToolUseID: b.ID}
	tool, ok := a.tools[b.Name]
	if !ok {
		res.Content, res.IsError = "tool "+b.Name+" is not available to the "+a.init.Role, true
		return res, ""
	}
	if tool.Core {
		in := b.Input
		if b.Name == "ask_human" || b.Name == "request_secret" || b.Name == "budget_exceeded" { // the core needs the tool_use id to resume later
			var m map[string]any
			_ = json.Unmarshal(in, &m)
			if m == nil {
				m = map[string]any{}
			}
			m["_tool_use_id"] = b.ID
			in, _ = json.Marshal(m)
		}
		r, err := a.call(b.Name, in)
		if err != nil {
			if errors.Is(err, errAborted) {
				return res, "aborted"
			}
			res.Content, res.IsError = "error: "+err.Error(), true
			a.log("result", res.Content)
			return res, ""
		}
		if r.Hibernate {
			a.log("state", "paused: waiting for the human")
			return res, "hibernated"
		}
		res.Content = r.Result
		a.log("result", firstLines(r.Result))
		if b.Name == "finish" && r.Done {
			return res, "done"
		}
		return res, ""
	}
	var in Args
	_ = json.Unmarshal(b.Input, &in)
	out, err := tool.Exec(a, ctx, in, b.Input)
	out = secrets.Redact(out, a.secretVals)
	if err != nil {
		if ctx.Err() != nil {
			return res, "aborted"
		}
		out = strings.TrimSpace(out + "\nerror: " + secrets.Redact(err.Error(), a.secretVals))
		res.IsError = true
	}
	res.Content = out
	a.log("result", firstLines(out))
	return res, ""
}

func firstLines(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > 4 {
		lines = append(lines[:4], fmt.Sprintf("… (%d lines)", len(lines)))
	}
	out := strings.Join(lines, "\n")
	if len(out) > 600 {
		out = out[:600] + "…"
	}
	return out
}
