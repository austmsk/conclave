package anthropic_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/austmsk/conclave/internal/contracts"
	"github.com/austmsk/conclave/internal/llm"
)

// replayFixture is a reply's content array, compact, with everything a
// re-encoding would change: characters Marshal escapes, escapes already
// written as such, unusual key order, and a field the adapter does not
// know.
const replayFixture = `[{"type":"thinking","thinking":"a < b && c > d, é 𝄞","signature":"sig+/=<&>"},` +
	`{"type":"redacted_thinking","data":"r<&>=="},` +
	`{"text":"I'll check <main> & \u0026 \u00e9 \u2028","type":"text","extra_field":{"z":1,"a":[true,null,1.50]}},` +
	`{"input":{"path":"a<b>&.go"},"name":"read_file","id":"toolu_1","type":"tool_use"}]`

// exchange answers the first request with content and records the second.
func exchange(t *testing.T, content string) (first llm.ProviderResponse, sent func(llm.ProviderRequest) []byte) {
	t.Helper()
	var bodies [][]byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodies = append(bodies, raw)
		_, _ = io.WriteString(w, `{"id":"msg_1","content":`+content+`,"stop_reason":"max_tokens","usage":{}}`)
	}))
	t.Cleanup(srv.Close)
	c := client(t, srv.URL)
	first, err := c.Complete(context.Background(), conversation())
	if err != nil {
		t.Fatal(err)
	}
	return first, func(req llm.ProviderRequest) []byte {
		if _, err := c.Complete(context.Background(), req); err != nil {
			t.Fatal(err)
		}
		return bodies[len(bodies)-1]
	}
}

// followUp is the conversation that continues after resp.
func followUp(resp llm.ProviderResponse) llm.ProviderRequest {
	req := conversation()
	req.Messages = []contracts.Message{
		{Role: contracts.MessageUser, Text: "Fix issue #12"},
		{Role: contracts.MessageAssistant, Text: resp.Text, ToolCalls: resp.ToolCalls, ProviderContent: resp.ProviderContent},
		{Role: contracts.MessageUser, Text: "Go on."},
	}
	return req
}

// sentContent is the assistant turn's content exactly as it was on the wire.
func sentContent(t *testing.T, body []byte) string {
	t.Helper()
	var wire struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		t.Fatalf("decoding request %s: %v", body, err)
	}
	if len(wire.Messages) < 2 || wire.Messages[1].Role != "assistant" {
		t.Fatalf("request %s has no assistant turn", body)
	}
	return string(wire.Messages[1].Content)
}

// TestAssistantContentReplayedUnchanged takes the adapter's own decoded
// ProviderContent and sends it back: the content array on the wire is the
// one the API sent, byte for byte.
func TestAssistantContentReplayedUnchanged(t *testing.T) {
	resp, send := exchange(t, replayFixture)
	if resp.Text == "" || len(resp.ToolCalls) != 1 || resp.ProviderContent == nil {
		t.Fatalf("reply %+v: want text, a call and provider content", resp)
	}
	if got := sentContent(t, send(followUp(resp))); got != replayFixture {
		t.Fatalf("sent\n%s\nwant\n%s", got, replayFixture)
	}
}

// TestUnreplayableTurnIsRebuilt: a turn the API would refuse if sent back
// keeps no ProviderContent, and is rebuilt from Text and ToolCalls.
func TestUnreplayableTurnIsRebuilt(t *testing.T) {
	const call = `{"type":"tool_use","id":"toolu_1","name":"read_file","input":{}}`
	const rebuiltCall = `{"type":"tool_use","id":"toolu_1","name":"read_file","input":{}}`
	const rebuilt = `[{"type":"text","text":"x"},` + rebuiltCall + `]`
	cases := []struct{ name, content, want string }{
		{"empty signature", `[{"type":"thinking","thinking":"t","signature":""},{"type":"text","text":"x"},` + call + `]`, rebuilt},
		{"no signature", `[{"type":"thinking","thinking":"t"},{"type":"text","text":"x"},` + call + `]`, rebuilt},
		{"empty text", `[{"type":"thinking","thinking":"t","signature":"s"},{"type":"text","text":""},` + call + `]`, `[` + rebuiltCall + `]`},
		{"empty content", `[]`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, send := exchange(t, tc.content)
			if resp.ProviderContent != nil {
				t.Fatalf("kept %s", resp.ProviderContent)
			}
			if tc.want == "" {
				return
			}
			if got := sentContent(t, send(followUp(resp))); got != tc.want {
				t.Fatalf("sent %s, want %s", got, tc.want)
			}
		})
	}
}

// TestForeignProviderContentIgnored: content another adapter wrote, or
// anything that is not this adapter's wrapper, is never sent; the turn is
// built from Text and ToolCalls. Only assistant turns are replayed.
func TestForeignProviderContentIgnored(t *testing.T) {
	const theirs = `[{"type":"text","text":"canary_foreign_content"}]`
	const built = `[{"type":"text","text":"mine"},{"type":"tool_use","id":"toolu_1","name":"read_file","input":{}}]`
	cases := []struct{ name, content string }{
		{"another provider", `{"provider":"openai","content":` + theirs + `}`},
		{"no wrapper", theirs},
		{"not JSON", `canary_foreign_content`},
		{"empty array", `{"provider":"anthropic","content":[]}`},
		{"not an array", `{"provider":"anthropic","content":{"text":"canary_foreign_content"}}`},
		{"no content", `{"provider":"anthropic"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, send := exchange(t, `[{"type":"text","text":"ok"}]`)
			turn := llm.ProviderResponse{
				Text:            "mine",
				ToolCalls:       []contracts.ToolCall{{ID: "toolu_1", Name: contracts.ToolReadFile}},
				ProviderContent: json.RawMessage(tc.content),
			}
			if got := sentContent(t, send(followUp(turn))); got != built {
				t.Fatalf("sent %s, want %s", got, built)
			}
		})
	}
	t.Run("user turn", func(t *testing.T) {
		_, send := exchange(t, `[{"type":"text","text":"ok"}]`)
		req := conversation()
		req.Messages = []contracts.Message{{
			Role: contracts.MessageUser, Text: "mine",
			ProviderContent: json.RawMessage(`{"provider":"anthropic","content":` + theirs + `}`),
		}}
		body := send(req)
		if want := `[{"type":"text","text":"mine"}]`; !containsMessage(t, body, want) {
			t.Fatalf("sent %s, want content %s", body, want)
		}
	})
}

// containsMessage reports whether the request's first message has content.
func containsMessage(t *testing.T, body []byte, content string) bool {
	t.Helper()
	var wire struct {
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		t.Fatalf("decoding request %s: %v", body, err)
	}
	return len(wire.Messages) == 1 && string(wire.Messages[0].Content) == content
}
