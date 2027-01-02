package llm

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/austmsk/conclave/internal/contracts"
)

// TestEstimateCountsProviderContentOnce: a message with ProviderContent is
// replayed as that, so the estimate counts it instead of Text and
// ToolCalls, which hold the same reply again. Tool results still count.
func TestEstimateCountsProviderContentOnce(t *testing.T) {
	x := func(n int) string { return strings.Repeat("x", n) }
	turn := contracts.Message{
		Role: contracts.MessageAssistant, Text: x(300),
		ToolCalls: []contracts.ToolCall{{Name: "read_file", Arguments: json.RawMessage(x(300))}},
	}
	replayed := turn
	replayed.ProviderContent = json.RawMessage(x(3000))
	results := contracts.Message{Role: contracts.MessageUser, ToolResults: []contracts.ToolResult{{Output: x(30)}}}
	cases := []struct {
		name string
		msgs []contracts.Message
		want int
	}{
		{"built from text and calls", []contracts.Message{turn, results}, (300+9+300+30)/3 + 1},
		{"replayed content only", []contracts.Message{replayed, results}, (3000+30)/3 + 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := estimateInputTokens(contracts.Request{Messages: tc.msgs}); got != tc.want {
				t.Errorf("estimate %d, want %d", got, tc.want)
			}
		})
	}
}
