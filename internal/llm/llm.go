// Package llm talks to model providers over plain HTTP. One internal message format (Anthropic-shaped);
// the OpenAI-compatible adapter converts it, which covers OpenAI, OpenRouter, DeepSeek, Gemini, Mistral,
// xAI, Groq and self-hosted servers (vLLM, Ollama, LM Studio).
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type Block struct {
	Type      string          `json:"type"` // text | tool_use | tool_result
	Text      string          `json:"text,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   string          `json:"content,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
}

type Msg struct {
	Role    string  `json:"role"` // user | assistant
	Content []Block `json:"content"`
}

type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"input_schema"`
}

type Request struct {
	Model     string
	System    string
	Messages  []Msg
	Tools     []Tool
	MaxTokens int
	// Window is the model's context window in tokens; when > 0, max_tokens is clamped so the
	// estimated input plus the output still fit the window (see clampMaxTokens). 0 disables the clamp.
	Window int
	// Params are request body fields for this specific model, merged after the provider's Extra.
	Params map[string]any
}

type Response struct {
	Content []Block
	In, Out int64
	Stop    string // finish_reason as the provider reported it
	// Reasoning is the length of the hidden reasoning text, when the provider returned it.
	Reasoning int
}

// mergeParams layers per-model params over the provider's Extra; the per-model value wins.
func mergeParams(extra, params map[string]any) map[string]any {
	if len(extra) == 0 && len(params) == 0 {
		return nil
	}
	out := make(map[string]any, len(extra)+len(params))
	for k, v := range extra {
		out[k] = v
	}
	for k, v := range params {
		out[k] = v
	}
	return out
}

// reasoningLen counts the hidden reasoning in whatever field the provider used.
func reasoningLen(msg map[string]any) int {
	n := 0
	for _, key := range []string{"reasoning", "reasoning_content"} {
		if s, ok := msg[key].(string); ok {
			n += len(s)
		}
	}
	if parts, ok := msg["reasoning_details"].([]any); ok {
		for _, p := range parts {
			if m, ok := p.(map[string]any); ok {
				if s, ok := m["text"].(string); ok {
					n += len(s)
				}
			}
		}
	}
	return n
}

type Provider interface {
	Chat(ctx context.Context, r Request) (*Response, error)
}

// Spec is everything needed to build a provider; the core resolves the key and hands it to the agent process.
type Spec struct {
	Kind    string         `json:"kind"`
	BaseURL string         `json:"base_url"`
	APIKey  string         `json:"api_key"`
	Extra   map[string]any `json:"extra"`
}

func New(s Spec) (Provider, error) {
	switch s.Kind {
	case "anthropic":
		if s.BaseURL == "" {
			s.BaseURL = "https://api.anthropic.com"
		}
		return &anthropic{s}, nil
	case "openai":
		if s.BaseURL == "" {
			return nil, fmt.Errorf("openai-compatible provider needs base_url")
		}
		return &openai{s}, nil
	case "mock":
		return Mock{}, nil
	}
	return nil, fmt.Errorf("unknown provider kind %q", s.Kind)
}

var client = &http.Client{Timeout: 10 * time.Minute}

// Retry policy for transient provider failures: network errors, 408, 409, 425, 429 and 5xx.
// A request that never got an answer (or hit a rate limit / a restarting backend) is worth waiting
// for; a rejected one (400, 401, 404, 422) is a bug in the request or the config and is returned as is.
var (
	Attempts      = 4                // total tries per request, 1 disables retrying
	RetryDelay    = time.Second      // first backoff; doubles per attempt
	MaxRetryDelay = 20 * time.Second // backoff ceiling (a Retry-After header wins if larger)
)

// retryable reports whether the status code is worth another attempt.
func retryable(status int) bool {
	switch status {
	case 408, 409, 425, 429, 500, 502, 503, 504, 522, 524:
		return true
	}
	return false
}

// jsonInt64 reads Retry-After style headers: seconds or an HTTP date.
func retryAfter(h http.Header, now time.Time) time.Duration {
	v := strings.TrimSpace(h.Get("retry-after"))
	if v == "" {
		return 0
	}
	if n, err := strconv.Atoi(v); err == nil && n > 0 {
		return time.Duration(n) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := t.Sub(now); d > 0 {
			return d
		}
	}
	return 0
}

// backoff doubles the delay and adds up to 25% of jitter so parallel agents do not retry in lockstep.
func backoff(d time.Duration) time.Duration {
	d *= 2
	if d > MaxRetryDelay {
		d = MaxRetryDelay
	}
	return d
}

func jitter(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	return d/2 + time.Duration(rand.Int63n(int64(d/2)+1))
}

// transient reports whether the transport-level error is worth another attempt.
func transient(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var ne net.Error
	return errors.As(err, &ne) // timeouts, refused, reset, dns hiccups
}

func post(ctx context.Context, url string, headers map[string]string, body map[string]any, extra map[string]any) (map[string]any, error) {
	for k, v := range extra {
		body[k] = v
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	delay := RetryDelay
	for attempt := 1; ; attempt++ {
		out, again, after, err := postOnce(ctx, url, headers, payload)
		if err == nil {
			return out, nil
		}
		if !again || attempt >= Attempts || ctx.Err() != nil {
			return nil, err
		}
		wait := jitter(delay)
		if after > wait { // the provider said how long to stay away; it wins
			wait = after
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(wait):
		}
		delay = backoff(delay)
	}
}

func postOnce(ctx context.Context, url string, headers map[string]string, payload []byte) (map[string]any, bool, time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(payload))
	if err != nil {
		return nil, false, 0, err
	}
	req.Header.Set("content-type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, transient(err), 0, err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	if res.StatusCode >= 300 {
		msg := string(raw)
		if e, ok := out["error"].(map[string]any); ok {
			if m, ok := e["message"].(string); ok {
				msg = m
			}
		}
		if len(msg) > 400 {
			n := 400
			for n > 0 && !utf8.RuneStart(msg[n]) {
				n--
			}
			msg = msg[:n]
		}
		status := res.StatusCode
		return nil, retryable(status), retryAfter(res.Header, time.Now()),
			fmt.Errorf("%s: HTTP %d: %s%s", url, status, msg, requestShape(payload))
	}
	if out == nil {
		// 200 with a body that is not JSON: usually a proxy or gateway page, worth another try.
		return nil, true, 0, fmt.Errorf("%s: HTTP %d: malformed response: %s", url, res.StatusCode, truncate(string(raw), 200))
	}
	return out, false, 0, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// requestShape describes the request for 4xx errors, where the message alone rarely says which part the
// provider disliked. No prompt text and no credentials: just the shape of the call.
func requestShape(payload []byte) string {
	var b struct {
		Model     string `json:"model"`
		MaxTokens int    `json:"max_tokens"`
		Messages  []any  `json:"messages"`
		Tools     []any  `json:"tools"`
	}
	if json.Unmarshal(payload, &b) != nil {
		return ""
	}
	return fmt.Sprintf(" (model=%s, messages=%d, tools=%d, max_tokens=%d)", b.Model, len(b.Messages), len(b.Tools), b.MaxTokens)
}

func num(v any) int64 {
	if f, ok := v.(float64); ok {
		return int64(f)
	}
	return 0
}

// ---- Anthropic Messages API

type anthropic struct{ s Spec }

func (a *anthropic) Chat(ctx context.Context, r Request) (*Response, error) {
	if a.s.APIKey == "" {
		return nil, fmt.Errorf("anthropic: no API key")
	}
	maxTok, merged := withMaxTokens(r, mergeParams(a.s.Extra, r.Params))
	body := map[string]any{"model": r.Model, "max_tokens": maxTok, "system": r.System, "messages": r.Messages}
	if len(r.Tools) > 0 {
		body["tools"] = r.Tools
	}
	out, err := post(ctx, strings.TrimRight(a.s.BaseURL, "/")+"/v1/messages",
		map[string]string{"x-api-key": a.s.APIKey, "anthropic-version": "2023-06-01"}, body, merged)
	if err != nil {
		return nil, err
	}
	resp := &Response{Stop: fmt.Sprint(out["stop_reason"])}
	if u, ok := out["usage"].(map[string]any); ok {
		resp.In, resp.Out = num(u["input_tokens"]), num(u["output_tokens"])
	}
	items, _ := out["content"].([]any)
	for _, it := range items {
		m, _ := it.(map[string]any)
		switch m["type"] {
		case "text":
			resp.Content = append(resp.Content, Block{Type: "text", Text: fmt.Sprint(m["text"])})
		case "tool_use":
			in := json.RawMessage("{}")
			if m["input"] != nil {
				if b, err := json.Marshal(m["input"]); err == nil {
					in = b
				}
			}
			resp.Content = append(resp.Content, Block{Type: "tool_use", ID: fmt.Sprint(m["id"]), Name: fmt.Sprint(m["name"]), Input: in})
		case "thinking":
			resp.Reasoning += len(fmt.Sprint(m["thinking"]))
		}
	}
	return resp, nil
}

// ---- OpenAI-compatible /chat/completions

type openai struct{ s Spec }

func (o *openai) Chat(ctx context.Context, r Request) (*Response, error) {
	maxTok, merged := withMaxTokens(r, mergeParams(o.s.Extra, r.Params))
	body := map[string]any{"model": r.Model, "max_tokens": maxTok, "messages": ToOpenAI(r.System, r.Messages)}
	if len(r.Tools) > 0 {
		var tools []any
		for _, t := range r.Tools {
			tools = append(tools, map[string]any{"type": "function", "function": map[string]any{"name": t.Name, "description": t.Description, "parameters": t.InputSchema}})
		}
		body["tools"] = tools
	}
	h := map[string]string{}
	if o.s.APIKey != "" {
		h["authorization"] = "Bearer " + o.s.APIKey
	}
	out, err := post(ctx, strings.TrimRight(o.s.BaseURL, "/")+"/chat/completions", h, body, merged)
	if err != nil {
		return nil, err
	}
	resp := &Response{}
	if u, ok := out["usage"].(map[string]any); ok {
		resp.In, resp.Out = num(u["prompt_tokens"]), num(u["completion_tokens"])
	}
	choices, _ := out["choices"].([]any)
	if len(choices) == 0 {
		return nil, fmt.Errorf("no choices in response")
	}
	ch, _ := choices[0].(map[string]any)
	resp.Stop = fmt.Sprint(ch["finish_reason"])
	msg, _ := ch["message"].(map[string]any)
	resp.Reasoning = reasoningLen(msg)
	switch c := msg["content"].(type) {
	case string:
		if c != "" {
			resp.Content = append(resp.Content, Block{Type: "text", Text: c})
		}
	case []any:
		// Some providers return content as an array of parts instead of a string.
		for _, part := range c {
			if pm, ok := part.(map[string]any); ok {
				if t, ok := pm["text"].(string); ok && t != "" {
					resp.Content = append(resp.Content, Block{Type: "text", Text: t})
				}
			}
		}
	}
	calls, _ := msg["tool_calls"].([]any)
	for i, c := range calls {
		cm, _ := c.(map[string]any)
		fn, _ := cm["function"].(map[string]any)
		args := fmt.Sprint(fn["arguments"])
		if !json.Valid([]byte(args)) {
			b, _ := json.Marshal(map[string]string{"_raw": args})
			args = string(b)
		}
		id, _ := cm["id"].(string)
		if id == "" {
			id = fmt.Sprintf("call_%d", i)
		}
		resp.Content = append(resp.Content, Block{Type: "tool_use", ID: id, Name: fmt.Sprint(fn["name"]), Input: json.RawMessage(args)})
	}
	return resp, nil
}

// ToOpenAI converts the internal history. Tool results must directly follow the assistant turn; text goes after them.
func ToOpenAI(system string, msgs []Msg) []map[string]any {
	out := []map[string]any{{"role": "system", "content": system}}
	for _, m := range msgs {
		var texts []string
		if m.Role == "assistant" {
			var calls []any
			for _, b := range m.Content {
				if b.Type == "text" {
					texts = append(texts, b.Text)
				} else if b.Type == "tool_use" {
					calls = append(calls, map[string]any{"id": b.ID, "type": "function", "function": map[string]any{"name": b.Name, "arguments": string(b.Input)}})
				}
			}
			am := map[string]any{"role": "assistant", "content": nil}
			if len(texts) > 0 {
				am["content"] = strings.Join(texts, "\n")
			}
			if len(calls) > 0 {
				am["tool_calls"] = calls
			}
			out = append(out, am)
			continue
		}
		for _, b := range m.Content {
			if b.Type == "tool_result" {
				out = append(out, map[string]any{"role": "tool", "tool_call_id": b.ToolUseID, "content": b.Content})
			} else if b.Type == "text" {
				texts = append(texts, b.Text)
			}
		}
		if len(texts) > 0 {
			out = append(out, map[string]any{"role": "user", "content": strings.Join(texts, "\n")})
		}
	}
	return out
}

// ListModels calls GET <base>/models on OpenAI-compatible servers (Ollama and vLLM support it).
func ListModels(ctx context.Context, s Spec) ([]string, error) {
	if s.Kind != "openai" {
		return nil, fmt.Errorf("model listing is only implemented for openai-compatible providers")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(s.BaseURL, "/")+"/models", nil)
	if err != nil {
		return nil, err
	}
	if s.APIKey != "" {
		req.Header.Set("authorization", "Bearer "+s.APIKey)
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(res.Body, 400))
		return nil, fmt.Errorf("HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(body)))
	}
	var out struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return nil, err
	}
	var ids []string
	for _, m := range out.Data {
		ids = append(ids, m.ID)
	}
	return ids, nil
}

// ---- model refs and families

func SplitRef(ref string) (provider, model string, err error) {
	i := strings.Index(ref, "/")
	if i <= 0 || i == len(ref)-1 {
		return "", "", fmt.Errorf("model ref %q must look like <provider>/<model>", ref)
	}
	model = ref[i+1:]
	if strings.Trim(model, "/:-") == "" {
		return "", "", fmt.Errorf("model ref %q has an empty model name", ref)
	}
	return ref[:i], model, nil
}

var families = []struct {
	re  *regexp.Regexp
	fam string
}{
	{regexp.MustCompile(`claude|anthropic`), "anthropic"}, {regexp.MustCompile(`gpt|openai|\bo\d`), "openai"},
	{regexp.MustCompile(`gemini|gemma|google`), "google"}, {regexp.MustCompile(`deepseek`), "deepseek"},
	{regexp.MustCompile(`glm|z-ai|zhipu`), "zhipu"}, {regexp.MustCompile(`qwen|qwq`), "qwen"},
	{regexp.MustCompile(`llama|meta-`), "meta"}, {regexp.MustCompile(`mistral|mixtral|codestral|devstral`), "mistral"},
	{regexp.MustCompile(`kimi|moonshot`), "moonshot"}, {regexp.MustCompile(`grok|x-ai`), "xai"}, {regexp.MustCompile(`minimax`), "minimax"},
}

// Family guesses the model family from the ref; routers like OpenRouter keep the vendor in the id.
func Family(ref string) string {
	p, m, err := SplitRef(ref)
	if err != nil {
		return ref
	}
	if p == "mock" {
		return "mock:" + m
	}
	l := strings.ToLower(ref)
	for _, f := range families {
		if f.re.MatchString(l) {
			return f.fam
		}
	}
	fields := strings.FieldsFunc(m, func(r rune) bool { return r == '/' || r == ':' || r == '-' })
	if len(fields) == 0 {
		return strings.ToLower(m) // no separators left to split on; the model part is the best name
	}
	return fields[0]
}
