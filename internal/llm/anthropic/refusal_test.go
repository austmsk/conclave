package anthropic_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/austmsk/conclave/internal/contracts"
	"github.com/austmsk/conclave/internal/llm"
)

// TestRefusalDecoded: a refusal is a normal reply with its category and its
// usage, whatever the shape of stop_details. Nothing in the content comes
// through, a complete tool call included, and the explanation never does.
func TestRefusalDecoded(t *testing.T) {
	const explanation = `"explanation":"canary_explanation_51c"`
	const content = `[{"type":"thinking","thinking":"canary_thought","signature":"s"},{"type":"text","text":"canary_text"},` +
		`{"type":"tool_use","id":"toolu_1","name":"write_file","input":{"path":"canary_path"}},{"type":"some_new_block"}]`
	cases := []struct{ name, details, want string }{
		{"known", `{"type":"refusal","category":"cyber",` + explanation + `}`, "cyber"},
		{"unknown but well formed", `{"category":"new_thing_9",` + explanation + `}`, "new_thing_9"},
		{"null category", `{"category":null,` + explanation + `}`, "unspecified"},
		{"no category", `{` + explanation + `}`, "unspecified"},
		{"null details", `null`, "unspecified"},
		{"no details", ``, "unspecified"},
		{"malformed category", `{"category":"Bad canary_category!"}`, "other"},
		{"empty category", `{"category":""}`, "other"},
		{"too long", `{"category":"` + strings.Repeat("a", 65) + `"}`, "other"},
		{"longest allowed", `{"category":"` + strings.Repeat("a", 64) + `"}`, strings.Repeat("a", 64)},
		{"number category", `{"category":7}`, "other"},
		{"object category", `{"category":{"canary":1}}`, "other"},
		{"details is a string", `"canary_details"`, "other"},
		{"details is an array", `[` + `{"category":"cyber"}]`, "other"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			details := ""
			if tc.details != "" {
				details = `"stop_details":` + tc.details + `,`
			}
			body := `{"id":"msg_r","content":` + content + `,"stop_reason":"refusal",` + details +
				`"usage":{"input_tokens":120,"output_tokens":30,"cache_creation_input_tokens":5,"cache_read_input_tokens":7}}`
			resp, err := client(t, server(t, http.StatusOK, body, nil).URL).Complete(context.Background(), conversation())
			if err != nil {
				t.Fatal(err)
			}
			assertRefusalOnly(t, resp, tc.want)
		})
	}
}

// assertRefusalOnly requires a billed refusal with category and nothing of
// the refused reply.
func assertRefusalOnly(t *testing.T, resp llm.ProviderResponse, category string) {
	t.Helper()
	if resp.StopReason != contracts.StopRefusal || resp.RefusalCategory != category {
		t.Fatalf("stop %q category %q, want refusal %q", resp.StopReason, resp.RefusalCategory, category)
	}
	if resp.ID != "msg_r" || resp.InputTokens != 120 || resp.OutputTokens != 30 ||
		resp.CacheWriteTokens != 5 || resp.CacheReadTokens != 7 {
		t.Fatalf("billed %+v", resp)
	}
	if resp.Text != "" || resp.ToolCalls != nil || resp.ProviderContent != nil {
		t.Fatalf("a refusal carried content: %+v", resp)
	}
	encoded, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprintf("%+v %s", resp, encoded); strings.Contains(got, "canary") {
		t.Fatalf("reply carries refused text: %s", got)
	}
}
