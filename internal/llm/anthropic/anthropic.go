package anthropic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/austmsk/conclave/internal/contracts"
	"github.com/austmsk/conclave/internal/llm"
)

const (
	// DefaultBaseURL is the public API endpoint.
	DefaultBaseURL = "https://api.anthropic.com"

	apiVersion = "2023-06-01"

	// maxErrorBody bounds how much of an error response is read.
	maxErrorBody = 4 << 10

	// DefaultTimeout bounds a whole request when New is given no client.
	// A non-streaming reply sends its headers only when generation is
	// done, so this has to cover the longest generation; ten minutes is
	// the API's own limit for non-streaming requests. Without it a
	// connection that stops responding holds a worker until the activity
	// times out. It is llm.MaxCallDuration, which budget reservations are
	// sized to outlast.
	DefaultTimeout = llm.MaxCallDuration
)

// Client is an llm.Provider for Anthropic.
type Client struct {
	key     string
	baseURL string
	http    *http.Client
}

var _ llm.Provider = (*Client)(nil)

// New returns a client. baseURL may be empty for DefaultBaseURL. It must be
// https, except on a loopback host, where tests run an httptest server: the
// key travels in a header, and plain http to anywhere else would send it in
// the clear. httpClient may be nil for a client with DefaultTimeout. A
// client given must have a timeout no longer than llm.MaxCallDuration: a
// call that ran longer would outlive its budget reservation and stop
// counting against the caps while still running. New keeps a copy of it
// that never follows a redirect, and leaves the caller's client as it was.
func New(apiKey, baseURL string, httpClient *http.Client) (*Client, error) {
	if apiKey == "" {
		return nil, errors.New("anthropic: no API key")
	}
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	if err := checkBaseURL(baseURL); err != nil {
		return nil, err
	}
	hc := http.Client{Timeout: DefaultTimeout}
	if httpClient != nil {
		if httpClient.Timeout <= 0 || httpClient.Timeout > llm.MaxCallDuration {
			return nil, fmt.Errorf("anthropic: client timeout %s must be positive and at most %s, which budget reservations cover",
				httpClient.Timeout, llm.MaxCallDuration)
		}
		hc = *httpClient
	}
	hc.CheckRedirect = refuseRedirect
	return &Client{key: apiKey, baseURL: baseURL, http: &hc}, nil
}

// refuseRedirect stops at the first redirect and hands back the 3xx
// response, which statusError reports. Following it would resend the
// request, key included, to wherever Location points: on a redirect to
// another host Go strips Authorization and cookies but copies x-api-key,
// and checkBaseURL's https rule is never applied to the new target.
func refuseRedirect(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

func checkBaseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("anthropic: parsing base URL: %w", err)
	}
	if u.Scheme == "https" && u.Host != "" {
		return nil
	}
	if u.Scheme == "http" && isLoopback(u.Hostname()) {
		return nil
	}
	return fmt.Errorf("anthropic: base URL %q must be https", u.Redacted())
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Complete sends one Messages API request. A reply the API billed but this
// adapter rejects comes back with its ID and usage alongside the error, as
// llm.Provider requires.
func (c *Client) Complete(ctx context.Context, req llm.ProviderRequest) (llm.ProviderResponse, error) {
	wire, err := encodeRequest(req)
	if err != nil {
		return llm.ProviderResponse{}, err
	}
	body, err := marshalUnescaped(wire)
	if err != nil {
		return llm.ProviderResponse{}, fmt.Errorf("anthropic: encoding request: %w", err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/messages", bytes.NewReader(body))
	if err != nil {
		return llm.ProviderResponse{}, fmt.Errorf("anthropic: building request: %w", err)
	}
	httpReq.Header.Set("content-type", "application/json")
	httpReq.Header.Set("anthropic-version", apiVersion)
	httpReq.Header.Set("x-api-key", c.key)

	resp, err := c.http.Do(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			return llm.ProviderResponse{}, fmt.Errorf("anthropic: %w", ctx.Err())
		}
		// A transport error names the URL but never the headers, so the key
		// cannot leak through it; the cause is still dropped to be sure.
		return llm.ProviderResponse{}, fmt.Errorf("anthropic: transport failure: %w", llm.ErrUnavailable)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return llm.ProviderResponse{}, c.statusError(resp)
	}
	var reply response
	if err := json.NewDecoder(resp.Body).Decode(&reply); err != nil {
		return llm.ProviderResponse{}, fmt.Errorf("anthropic: decoding response: %w", err)
	}
	return decodeResponse(reply)
}

// statusError maps an HTTP failure to a typed error. Only the status and
// the API's error type are kept. The message is dropped: validation
// messages can quote the request, which is repository content, and this
// error travels into Temporal history and traces, which for sensitive and
// local-only repositories must not carry it (FR-SEC13). The type is
// redacted of the key in case a server ever echoes it.
func (c *Client) statusError(resp *http.Response) error {
	var body struct {
		Error struct {
			Type string `json:"type"`
		} `json:"error"`
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	_ = json.Unmarshal(raw, &body)
	errType := strings.ReplaceAll(body.Error.Type, c.key, "[redacted]")
	detail := fmt.Sprintf("anthropic: HTTP %d %s", resp.StatusCode, errType)

	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		if wait := retryAfter(resp.Header.Get("retry-after")); wait > 0 {
			return &llm.RateLimitError{RetryAfter: wait, Detail: detail}
		}
		return fmt.Errorf("%s: %w", detail, llm.ErrRateLimited)
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return fmt.Errorf("%s: %w", detail, llm.ErrAuth)
	case resp.StatusCode >= 500 || resp.StatusCode == http.StatusRequestTimeout:
		// Includes 529 overloaded.
		return fmt.Errorf("%s: %w", detail, llm.ErrUnavailable)
	case resp.StatusCode >= 400:
		// The API refused this request as made: a bad parameter, an
		// oversized body, a retired model. Sending it again cannot succeed,
		// so it is ErrInvalidRequest, which IsPermanent reports.
		return fmt.Errorf("%s: %w", detail, llm.ErrInvalidRequest)
	case resp.StatusCode >= 300:
		// A redirect, which is never followed (see refuseRedirect). The
		// configured endpoint is not the API, and asking it again will
		// not change that.
		return fmt.Errorf("%s: redirect not followed: %w", detail, llm.ErrUnsupportedReply)
	default:
		return errors.New(detail)
	}
}

// retryAfter reads a Retry-After header in seconds, the form the API sends.
// Anything else is ignored, leaving the interval to the retry policy.
func retryAfter(v string) time.Duration {
	secs, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || secs <= 0 {
		return 0
	}
	return time.Duration(secs) * time.Second
}

// Wire types for the Messages API.

type request struct {
	Model        string        `json:"model"`
	System       string        `json:"system,omitempty"`
	Messages     []message     `json:"messages"`
	Tools        []tool        `json:"tools,omitempty"`
	MaxTokens    int           `json:"max_tokens"`
	OutputConfig *outputConfig `json:"output_config,omitempty"`
}

type outputConfig struct {
	Effort string `json:"effort"`
}

// message's Content is the []block built here, or the json.RawMessage of an
// earlier reply, sent back unchanged.
type message struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

type block struct {
	Type string `json:"type"`

	// text
	Text string `json:"text,omitempty"`

	// thinking, in replies only: the text itself is never decoded.
	Signature string `json:"signature,omitempty"`

	// tool_use
	ID    string          `json:"id,omitempty"`
	Name  string          `json:"name,omitempty"`
	Input json.RawMessage `json:"input,omitempty"`

	// tool_result
	ToolUseID string `json:"tool_use_id,omitempty"`
	Content   string `json:"content,omitempty"`
	IsError   bool   `json:"is_error,omitempty"`
}

type tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
}

// response keeps Content raw, so it can be replayed exactly, and
// StopDetails raw, so an unexpected shape there cannot fail the decode and
// lose the usage.
type response struct {
	ID          string          `json:"id"`
	Content     json.RawMessage `json:"content"`
	StopReason  string          `json:"stop_reason"`
	StopDetails json.RawMessage `json:"stop_details"`
	Usage       struct {
		InputTokens              int `json:"input_tokens"`
		OutputTokens             int `json:"output_tokens"`
		CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
		CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	} `json:"usage"`
}

// encodeRequest refuses a message with nothing in it, which the API would
// reject with a 400 after the request had already been rate-limited.
func encodeRequest(req llm.ProviderRequest) (request, error) {
	out := request{Model: req.Model, System: req.System, MaxTokens: req.MaxTokens}
	if req.Effort != "" {
		out.OutputConfig = &outputConfig{Effort: req.Effort}
	}
	for i, m := range req.Messages {
		if content := replayContent(m); content != nil {
			out.Messages = append(out.Messages, message{Role: string(m.Role), Content: content})
			continue
		}
		blocks := encodeBlocks(m)
		if len(blocks) == 0 {
			return request{}, fmt.Errorf("anthropic: message %d (%s) has no text, tool calls, or tool results", i, m.Role)
		}
		out.Messages = append(out.Messages, message{Role: string(m.Role), Content: blocks})
	}
	for _, t := range req.Tools {
		schema := t.Parameters
		if len(schema) == 0 || string(schema) == "null" {
			// The API requires an object schema; a tool without
			// parameters takes an empty object.
			schema = json.RawMessage(`{"type":"object"}`)
		}
		out.Tools = append(out.Tools, tool{Name: string(t.Name), Description: t.Description, InputSchema: schema})
	}
	return out, nil
}

// providerContent is what this adapter puts in ProviderContent: the reply's
// content array under the adapter's name, so another adapter's is never
// replayed as its own.
type providerContent struct {
	Provider string          `json:"provider"`
	Content  json.RawMessage `json:"content"`
}

// replayContent returns the content array of an assistant turn this adapter
// wrote, or nil when the message must be built from Text and ToolCalls.
func replayContent(m contracts.Message) json.RawMessage {
	if m.Role != contracts.MessageAssistant || len(m.ProviderContent) == 0 {
		return nil
	}
	var kept providerContent
	if json.Unmarshal(m.ProviderContent, &kept) != nil || kept.Provider != llm.ProviderAnthropic {
		return nil
	}
	var blocks []json.RawMessage
	if json.Unmarshal(kept.Content, &blocks) != nil || len(blocks) == 0 {
		return nil
	}
	return kept.Content
}

// marshalUnescaped is json.Marshal without HTML escaping. Marshal rewrites
// <, > and & even inside a RawMessage, and a replayed turn must go back as
// it came. A literal U+2028 or U+2029 is still written as its escape, which
// decodes to the same string.
func marshalUnescaped(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// encodeBlocks puts tool results first in a user turn, as the API requires,
// and text before tool calls in an assistant turn.
func encodeBlocks(m contracts.Message) []block {
	var out []block
	for _, r := range m.ToolResults {
		out = append(out, toolResultBlock(r))
	}
	if m.Text != "" {
		out = append(out, block{Type: "text", Text: m.Text})
	}
	for _, c := range m.ToolCalls {
		input := c.Arguments
		if len(input) == 0 {
			input = json.RawMessage(`{}`)
		}
		out = append(out, block{Type: "tool_use", ID: c.ID, Name: string(c.Name), Input: input})
	}
	return out
}

// toolResultBlock reports a refusal or failure as an error result, with the
// error first so the model sees why before any partial output. A tool that
// succeeds silently sends no content: the Messages API reference lists
// tool_result content as optional (checked 2026-10-15).
func toolResultBlock(r contracts.ToolResult) block {
	b := block{Type: "tool_result", ToolUseID: r.CallID, Content: r.Output}
	if r.Error != "" {
		b.IsError = true
		b.Content = r.Error
		if r.Output != "" {
			b.Content += "\n" + r.Output
		}
	}
	return b
}

// decodeResponse reads usage before anything that can fail, so a rejected
// reply still reports what the API billed for it.
func decodeResponse(w response) (llm.ProviderResponse, error) {
	billed, err := decodeUsage(w)
	if err != nil {
		return billed, err
	}
	out, err := decodeContent(w, billed)
	if err != nil {
		return billed, err
	}
	return out, nil
}

// decodeUsage reads the reply's ID and token counts. A negative count is
// not a bill anything can be charged: the reply is refused as malformed and
// that count is dropped, while the counts that are not negative are still
// reported, so the router charges what the reply can be trusted to have
// cost.
func decodeUsage(w response) (llm.ProviderResponse, error) {
	u := w.Usage
	billed := llm.ProviderResponse{
		ID:               w.ID,
		InputTokens:      max(u.InputTokens, 0),
		CacheWriteTokens: max(u.CacheCreationInputTokens, 0),
		CacheReadTokens:  max(u.CacheReadInputTokens, 0),
		OutputTokens:     max(u.OutputTokens, 0),
	}
	if min(u.InputTokens, u.CacheCreationInputTokens, u.CacheReadInputTokens, u.OutputTokens) < 0 {
		return billed, fmt.Errorf("anthropic: reply reports negative usage (input %d, cache write %d, cache read %d, output %d): %w",
			u.InputTokens, u.CacheCreationInputTokens, u.CacheReadInputTokens, u.OutputTokens, llm.ErrMalformedReply)
	}
	return billed, nil
}

// decodeContent fills out from the reply. A reply without an ID is refused:
// the cost event is keyed on it, and without one a retried write could not
// be recognised as a duplicate. A refusal's content is discarded unread,
// because a refusal can follow a complete tool call, which must not run.
func decodeContent(w response, out llm.ProviderResponse) (llm.ProviderResponse, error) {
	if w.ID == "" {
		return out, fmt.Errorf("anthropic: reply has no id: %w", llm.ErrMalformedReply)
	}
	stop, err := stopReason(w.StopReason)
	if err != nil {
		return out, err
	}
	out.StopReason = stop
	if stop == contracts.StopRefusal {
		out.RefusalCategory = refusalCategory(w.StopDetails)
		return out, nil
	}
	var blocks []block
	if len(w.Content) > 0 && json.Unmarshal(w.Content, &blocks) != nil {
		// The decoder's error is dropped: it can quote the content.
		return out, fmt.Errorf("anthropic: reply content does not decode: %w", llm.ErrMalformedReply)
	}
	if err := readBlocks(blocks, &out); err != nil {
		return out, err
	}
	if stop == contracts.StopToolUse && len(out.ToolCalls) == 0 {
		return out, fmt.Errorf("anthropic: stop reason tool_use with no tool calls: %w", llm.ErrMalformedReply)
	}
	if !replayable(blocks) {
		return out, nil
	}
	out.ProviderContent, err = marshalUnescaped(providerContent{Provider: llm.ProviderAnthropic, Content: w.Content})
	if err != nil {
		// Not wrapped, for the same reason as above.
		return out, fmt.Errorf("anthropic: keeping reply content: %w", llm.ErrMalformedReply)
	}
	return out, nil
}

// readBlocks fills out's text and tool calls. Thinking blocks have neither:
// they reach the next request only through ProviderContent.
func readBlocks(blocks []block, out *llm.ProviderResponse) error {
	for _, b := range blocks {
		switch b.Type {
		case "text":
			out.Text += b.Text
		case "tool_use":
			out.ToolCalls = append(out.ToolCalls, contracts.ToolCall{ID: b.ID, Name: contracts.ToolName(b.Name), Arguments: b.Input})
		case "thinking", "redacted_thinking":
		default:
			return fmt.Errorf("anthropic: content block type %q: %w", b.Type, llm.ErrUnsupportedReply)
		}
	}
	return nil
}

// replayable reports whether the API would accept this turn sent back. A
// reply cut off by max_tokens can hold a thinking block with no signature,
// and the API refuses an empty signature with a 400; it also requires a
// text block to have at least one character, and a turn to have content.
// Such a turn is rebuilt from Text and ToolCalls instead.
func replayable(blocks []block) bool {
	for _, b := range blocks {
		if b.Type == "thinking" && b.Signature == "" || b.Type == "text" && b.Text == "" {
			return false
		}
	}
	return len(blocks) > 0
}

// categoryRE is the shape of a refusal category: a short code, which is
// safe to record and show.
var categoryRE = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

// refusalCategory reads stop_details.category: unspecified when there is
// none, and other when it is not a short code. stop_details.explanation is
// never read: it is the provider's text and could quote the request.
func refusalCategory(details json.RawMessage) string {
	var d struct {
		Category json.RawMessage `json:"category"`
	}
	if len(details) > 0 && json.Unmarshal(details, &d) != nil {
		return "other"
	}
	if len(d.Category) == 0 || string(d.Category) == "null" {
		return "unspecified"
	}
	var category string
	if json.Unmarshal(d.Category, &category) != nil || !categoryRE.MatchString(category) {
		return "other"
	}
	return category
}

// stopReason fails on values it does not know, so a new API behaviour shows
// up as an error rather than as an agent that stops for no visible reason.
func stopReason(s string) (contracts.StopReason, error) {
	switch s {
	case "end_turn", "stop_sequence":
		return contracts.StopEndTurn, nil
	case "tool_use":
		return contracts.StopToolUse, nil
	case "max_tokens":
		return contracts.StopMaxTokens, nil
	case "refusal":
		return contracts.StopRefusal, nil
	default:
		return "", fmt.Errorf("anthropic: stop reason %q: %w", s, llm.ErrUnsupportedReply)
	}
}
