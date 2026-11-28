// Package mcp is a minimal Model Context Protocol client: stdio and Streamable HTTP transports,
// initialize, tools/list and tools/call. It is what makes a plugin: any MCP server becomes agent tools.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"os/exec"
	"strings"
	"sync"
	"time"

	"code418/internal/envx"
)

const protocolVersion = "2025-06-18"

type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

// Spec describes how to reach a server. Env and Headers are already resolved (secrets substituted).
type Spec struct {
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Dir     string            `json:"dir,omitempty"`
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}

type Client struct {
	spec    Spec
	mu      sync.Mutex
	nextID  int64
	pending map[int64]chan rpcResp

	// stdio
	cmd   *exec.Cmd
	stdin io.WriteCloser
	dead  chan struct{}

	// http
	sessMu  sync.Mutex
	session string
	http    *http.Client
}

type rpcResp struct {
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// Start connects and performs the initialize handshake.
func Start(ctx context.Context, s Spec) (*Client, error) {
	c := &Client{spec: s, pending: map[int64]chan rpcResp{}, dead: make(chan struct{})}
	if s.URL != "" {
		c.http = &http.Client{Timeout: 5 * time.Minute}
	} else {
		if s.Command == "" {
			return nil, fmt.Errorf("plugin needs a command or a url")
		}
		c.cmd = exec.Command(s.Command, s.Args...)
		c.cmd.Dir = s.Dir
		c.cmd.Env = envx.Safe() // the core's own keys do not reach plugin servers; plugins get their configured env
		for k, v := range s.Env {
			c.cmd.Env = append(c.cmd.Env, k+"="+v)
		}
		var err error
		if c.stdin, err = c.cmd.StdinPipe(); err != nil {
			return nil, err
		}
		out, err := c.cmd.StdoutPipe()
		if err != nil {
			return nil, err
		}
		c.cmd.Stderr = io.Discard
		if err := c.cmd.Start(); err != nil {
			return nil, err
		}
		go c.readLoop(out)
	}
	var init struct {
		ServerInfo struct{ Name, Version string } `json:"serverInfo"`
	}
	err := c.call(ctx, "initialize", map[string]any{
		"protocolVersion": protocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "code418", "version": "0.1"},
	}, &init)
	if err != nil {
		c.Close()
		return nil, fmt.Errorf("initialize: %w", err)
	}
	_ = c.notify("notifications/initialized")
	return c, nil
}

func (c *Client) readLoop(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var m struct {
			ID *int64 `json:"id"`
			rpcResp
		}
		if json.Unmarshal(sc.Bytes(), &m) != nil || m.ID == nil {
			continue // notifications and server→client requests are ignored
		}
		c.mu.Lock()
		ch := c.pending[*m.ID]
		delete(c.pending, *m.ID)
		c.mu.Unlock()
		if ch != nil {
			ch <- m.rpcResp
		}
	}
	close(c.dead)
}

func (c *Client) notify(method string) error {
	msg := map[string]any{"jsonrpc": "2.0", "method": method}
	if c.http != nil {
		_, err := c.post(context.Background(), msg)
		return err
	}
	return c.write(msg)
}

func (c *Client) write(v any) error {
	b, _ := json.Marshal(v)
	c.mu.Lock()
	defer c.mu.Unlock()
	_, err := c.stdin.Write(append(b, '\n'))
	return err
}

func (c *Client) call(ctx context.Context, method string, params any, out any) error {
	c.mu.Lock()
	c.nextID++
	id := c.nextID
	c.mu.Unlock()
	msg := map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}
	var resp rpcResp
	if c.http != nil {
		r, err := c.post(ctx, msg)
		if err != nil {
			return err
		}
		resp = *r
	} else {
		ch := make(chan rpcResp, 1)
		c.mu.Lock()
		c.pending[id] = ch
		c.mu.Unlock()
		defer func() {
			c.mu.Lock()
			delete(c.pending, id)
			c.mu.Unlock()
		}()
		if err := c.write(msg); err != nil {
			return err
		}
		select {
		case resp = <-ch:
		case <-c.dead:
			return fmt.Errorf("plugin process exited")
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if resp.Error != nil {
		return fmt.Errorf("%s (code %d)", resp.Error.Message, resp.Error.Code)
	}
	if out != nil {
		return json.Unmarshal(resp.Result, out)
	}
	return nil
}

// post implements Streamable HTTP: the reply is either JSON or an SSE stream carrying the JSON-RPC response.
func (c *Client) post(ctx context.Context, msg map[string]any) (*rpcResp, error) {
	b, _ := json.Marshal(msg)
	req, err := http.NewRequestWithContext(ctx, "POST", c.spec.URL, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("content-type", "application/json")
	req.Header.Set("accept", "application/json, text/event-stream")
	req.Header.Set("mcp-protocol-version", protocolVersion)
	c.sessMu.Lock()
	session := c.session
	c.sessMu.Unlock()
	if session != "" {
		req.Header.Set("mcp-session-id", session)
	}
	for k, v := range c.spec.Headers {
		req.Header.Set(k, v)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if s := res.Header.Get("mcp-session-id"); s != "" {
		c.sessMu.Lock()
		c.session = s
		c.sessMu.Unlock()
	}
	if res.StatusCode == http.StatusAccepted || msg["id"] == nil {
		return &rpcResp{}, nil
	}
	if res.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(res.Body, 400))
		return nil, fmt.Errorf("HTTP %d: %s", res.StatusCode, body)
	}
	if strings.HasPrefix(res.Header.Get("content-type"), "text/event-stream") {
		sc := bufio.NewScanner(res.Body)
		sc.Buffer(make([]byte, 1<<20), 64<<20)
		for sc.Scan() {
			line := sc.Text()
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			var m struct {
				ID *int64 `json:"id"`
				rpcResp
			}
			if json.Unmarshal([]byte(strings.TrimSpace(line[5:])), &m) == nil && m.ID != nil {
				return &m.rpcResp, nil
			}
		}
		return nil, fmt.Errorf("event stream ended without a response")
	}
	var r rpcResp
	return &r, json.NewDecoder(res.Body).Decode(&r)
}

// Tools lists every tool, following pagination.
func (c *Client) Tools(ctx context.Context) ([]Tool, error) {
	var all []Tool
	cursor := ""
	for {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var page struct {
			Tools      []Tool `json:"tools"`
			NextCursor string `json:"nextCursor"`
		}
		if err := c.call(ctx, "tools/list", params, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Tools...)
		if page.NextCursor == "" {
			return all, nil
		}
		cursor = page.NextCursor
	}
}

// Call runs a tool and flattens its content to text. isError results come back as an error.
func (c *Client) Call(ctx context.Context, name string, args json.RawMessage) (string, error) {
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	var res struct {
		Content []struct {
			Type     string          `json:"type"`
			Text     string          `json:"text"`
			MimeType string          `json:"mimeType"`
			Resource json.RawMessage `json:"resource"`
		} `json:"content"`
		StructuredContent json.RawMessage `json:"structuredContent"`
		IsError           bool            `json:"isError"`
	}
	if err := c.call(ctx, "tools/call", map[string]any{"name": name, "arguments": args}, &res); err != nil {
		return "", err
	}
	var parts []string
	for _, p := range res.Content {
		switch p.Type {
		case "text":
			parts = append(parts, p.Text)
		case "resource":
			parts = append(parts, string(p.Resource))
		default:
			parts = append(parts, fmt.Sprintf("[%s content, %s]", p.Type, p.MimeType))
		}
	}
	if len(parts) == 0 && len(res.StructuredContent) > 0 {
		parts = append(parts, string(res.StructuredContent))
	}
	out := strings.Join(parts, "\n")
	if res.IsError {
		return out, fmt.Errorf("%s", out)
	}
	return out, nil
}

func (c *Client) Close() {
	if c.cmd != nil && c.cmd.Process != nil {
		_ = c.stdin.Close()
		done := make(chan struct{})
		go func() { _ = c.cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			_ = c.cmd.Process.Kill()
		}
	}
}
