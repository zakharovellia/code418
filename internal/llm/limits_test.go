package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func msgOf(chars int) []Msg {
	return []Msg{{Role: "user", Content: []Block{{Type: "text", Text: strings.Repeat("x", chars)}}}}
}

// The clamp follows pi's numbers; each case pins one branch of the formula.
func TestClampMaxTokens(t *testing.T) {
	cases := []struct {
		name         string
		window, want int
		chars        int
		expected     int
	}{
		{"no window disables the clamp", 0, 500000, 10, 500000},
		{"small input keeps the cap", 1048576, 943718, 100, 943718},
		{"mid input clamps to the room", 1048576, 943718, 2000000, 473574},
		{"near-full input keeps 32k", 1048576, 943718, 4000000, 32768},
		{"input over the window floors at 1", 5000, 100, 100000, 1},
		{"want below the room passes", 100000, 100, 100, 100},
	}
	for _, c := range cases {
		if got := clampMaxTokens(c.window, c.want, "", msgOf(c.chars), nil); got != c.expected {
			t.Errorf("%s: got %d, want %d", c.name, got, c.expected)
		}
	}
}

// A request body must carry the clamped cap: default for unconfigured models, per-model param
// clamped into the window, and the explicit field clamped as well.
func TestOpenAIChatAppliesOutputLimit(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer srv.Close()
	p, err := New(Spec{Kind: "openai", BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	msgs := msgOf(2)

	got = nil
	if _, err := p.Chat(ctx, Request{Model: "m", Messages: msgs}); err != nil {
		t.Fatal(err)
	}
	if got["max_tokens"] != float64(DefaultMaxTokens) {
		t.Errorf("default: got %v, want %d", got["max_tokens"], DefaultMaxTokens)
	}

	got = nil
	_, err = p.Chat(ctx, Request{Model: "m", Messages: msgs, MaxTokens: 100, Window: 50000,
		Params: map[string]any{"max_tokens": float64(60000), "reasoning": map[string]any{"effort": "max"}}})
	if err != nil {
		t.Fatal(err)
	}
	if got["max_tokens"] != float64(45903) {
		t.Errorf("param clamp: got %v, want 45903", got["max_tokens"])
	}
	if _, ok := got["reasoning"]; !ok {
		t.Errorf("reasoning param lost in the merge: %v", got)
	}

	got = nil
	_, err = p.Chat(ctx, Request{Model: "m", Messages: msgs, MaxTokens: 500000, Window: 30000})
	if err != nil {
		t.Fatal(err)
	}
	if got["max_tokens"] != float64(25903) {
		t.Errorf("field clamp: got %v, want 25903", got["max_tokens"])
	}
}
