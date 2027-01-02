package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/austmsk/conclave/internal/agent/agenttest"
	"github.com/austmsk/conclave/internal/contracts"
	"github.com/austmsk/conclave/internal/llm/anthropic"
	"github.com/austmsk/conclave/internal/llm/faketest"
)

// api is a scripted Messages API: it answers requests with replies in
// order and keeps every request body.
type api struct {
	mu      sync.Mutex
	replies []apiReply
	bodies  [][]byte
}

type apiReply struct {
	status int
	body   string
}

func reply(content, stop string) apiReply {
	return apiReply{status: http.StatusOK, body: fmt.Sprintf(
		`{"id":"msg_%s","content":%s,"stop_reason":%q,"usage":{"input_tokens":100,"output_tokens":20}}`,
		stop, content, stop)}
}

func (a *api) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.bodies = append(a.bodies, raw)
	next := apiReply{status: http.StatusInternalServerError}
	if len(a.replies) > 0 {
		next, a.replies = a.replies[0], a.replies[1:]
	}
	// Each reply needs its own ID, which the cost ledger keys on.
	body := strings.Replace(next.body, `"id":"msg_`, fmt.Sprintf(`"id":"msg_%d_`, len(a.bodies)), 1)
	w.WriteHeader(next.status)
	_, _ = io.WriteString(w, body)
}

// requests is every request body received.
func (a *api) requests() [][]byte {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.bodies)
}

// apiRig is a runner over the real adapter, talking to a scripted API.
func apiRig(t *testing.T, replies ...apiReply) (*rig, *api, *requestSpy, *faketest.Costs) {
	t.Helper()
	script := &api{replies: replies}
	srv := httptest.NewServer(script)
	t.Cleanup(srv.Close)
	client, err := anthropic.New("canary_agent_test_key", srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	router, costs := agenttest.RouterOver(t, agenttest.Options{}, client)
	spy := &requestSpy{inner: router}
	return newRig(t, spy), script, spy, costs
}

// requestSpy keeps a copy of every request as it was when it was made, and
// every reply.
type requestSpy struct {
	inner     contracts.Router
	requests  []contracts.Request
	responses []contracts.Response
}

func (c *requestSpy) Complete(ctx context.Context, req contracts.Request) (contracts.Response, error) {
	c.requests = append(c.requests, snapshot(req))
	resp, err := c.inner.Complete(ctx, req)
	c.responses = append(c.responses, resp)
	return resp, err
}

func (c *requestSpy) Embed(ctx context.Context, repoID string, texts []string) ([][]float32, error) {
	return c.inner.Embed(ctx, repoID, texts)
}

// snapshot copies every slice of req the loop could later change. It is not
// a JSON round trip, which would drop ProviderContent.
func snapshot(req contracts.Request) contracts.Request {
	out := req
	out.Messages = slices.Clone(req.Messages)
	for i := range out.Messages {
		m := &out.Messages[i]
		m.ProviderContent = bytes.Clone(m.ProviderContent)
		m.ToolResults = slices.Clone(m.ToolResults)
		m.ToolCalls = slices.Clone(m.ToolCalls)
		for j := range m.ToolCalls {
			m.ToolCalls[j].Arguments = bytes.Clone(m.ToolCalls[j].Arguments)
		}
	}
	out.Tools = slices.Clone(req.Tools)
	for i := range out.Tools {
		out.Tools[i].Parameters = bytes.Clone(out.Tools[i].Parameters)
	}
	return out
}

// thinking is a provider content as the adapter keeps it.
func thinking(text string) json.RawMessage {
	return json.RawMessage(`{"provider":"anthropic","content":[{"type":"thinking","thinking":"` + text + `","signature":"s"}]}`)
}

// TestHistoryIsAppendOnly: the API refuses replayed thinking when the
// system prompt, the tools or an earlier message has changed since, so each
// request must extend the one before it. The session takes every path that
// adds a message: tool results, a nudge, an invalid report's repair.
func TestHistoryIsAppendOnly(t *testing.T) {
	turns := []faketest.Turn{
		turnCalls(readCall("c1", "a.txt"), readCall("c2", "missing.txt")),
		turnText(contracts.StopEndTurn, "I am done."),
		turnCalls(readCall("c3", "a.txt")),
		turnCalls(callOf("c4", contracts.ToolReadFile, `{"path":"a.txt"}`), finishCall("c5")),
		turnCalls(finishCall("c6")),
	}
	for i := range turns {
		turns[i].Response.ProviderContent = thinking(fmt.Sprintf("turn %d", i))
	}
	router, provider := agenttest.Router(t, turns...)
	spy := &requestSpy{inner: router}
	g := newRig(t, spy)
	seedFiles(t, g.sb, map[string]string{"a.txt": "a"})
	if out, err := g.run(t, testSpec(nil)); err != nil || out.Reason != "" {
		t.Fatalf("Run: %q, %v", out.Reason, err)
	}
	if provider.Remaining() != 0 || len(spy.requests) != len(turns) {
		t.Fatalf("%d requests, %d turns unused", len(spy.requests), provider.Remaining())
	}
	for i := 1; i < len(spy.requests); i++ {
		assertExtends(t, i, spy.requests[i-1], spy.requests[i])
	}
	// The final state of the shared history, not only each snapshot.
	last := provider.Requests()[len(turns)-1]
	for i, m := range last.Messages {
		if !reflect.DeepEqual(m, spy.requests[len(turns)-1].Messages[i]) {
			t.Errorf("message %d was changed after it was sent", i)
		}
	}
	if got := string(last.Messages[1].ProviderContent); got != string(thinking("turn 0")) {
		t.Errorf("first assistant turn carries %q", got)
	}
}

func assertExtends(t *testing.T, n int, prev, next contracts.Request) {
	t.Helper()
	if next.System != prev.System || !reflect.DeepEqual(next.Tools, prev.Tools) {
		t.Errorf("request %d changed the system prompt or the tools", n)
	}
	if len(next.Messages) <= len(prev.Messages) {
		t.Fatalf("request %d has %d messages, after %d", n, len(next.Messages), len(prev.Messages))
	}
	if !reflect.DeepEqual(next.Messages[:len(prev.Messages)], prev.Messages) {
		t.Errorf("request %d does not start with request %d's messages", n, n-1)
	}
}

// TestCanaryInThinkingNotPersisted: model reasoning is replayed to the API
// and goes nowhere else. The canary is in thinking content, and for the
// refusal in the explanation and text too; nothing the session persists or
// returns may hold it, whether the session succeeds or fails.
func TestCanaryInThinkingNotPersisted(t *testing.T) {
	const canary = "canary_thinking_8d2f"
	const thought = `{"type":"thinking","thinking":"` + canary + `","signature":"sig_` + canary + `"},` +
		`{"type":"redacted_thinking","data":"` + canary + `"}`
	read := reply(`[`+thought+`,{"type":"tool_use","id":"t1","name":"read_file","input":{"path":"a.txt"}}]`, "tool_use")
	finish := reply(`[`+thought+`,{"type":"tool_use","id":"t2","name":"finish","input":`+validReport+`}]`, "tool_use")
	refusal := reply(`[`+thought+`,{"type":"text","text":"`+canary+`"}]`, "refusal")
	refusal.body = strings.Replace(refusal.body, `"usage"`, `"stop_details":{"category":"cyber","explanation":"`+canary+`"},"usage"`, 1)
	cases := []struct {
		name    string
		then    apiReply
		wantErr bool
	}{
		{"finishes", finish, false},
		{"unsupported block", reply(`[`+thought+`,{"type":"image"}]`, "end_turn"), true},
		{"content does not decode", reply(`"`+canary+`"`, "end_turn"), true},
		{"tool_use with no calls", reply(`[`+thought+`]`, "tool_use"), true},
		{"refused", refusal, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g, script, spy, costs := apiRig(t, read, tc.then)
			seedFiles(t, g.sb, map[string]string{"a.txt": "a"})
			out, err := g.run(t, testSpec(nil))
			if tc.wantErr != (err != nil) {
				t.Fatalf("Run: %q, %v", out.Reason, err)
			}
			sent := script.requests()
			if len(sent) != 2 || !bytes.Contains(sent[1], []byte(canary)) {
				t.Fatal("the canary never reached the next request, so the test proves nothing")
			}
			assertNoCanary(t, canary, persisted(t, g, out, err, spy, costs))
		})
	}
}

// persisted renders everything the session recorded, returned or passed to
// the router, as it would be stored or logged.
func persisted(t *testing.T, g *rig, out contracts.SessionOutput, err error, spy *requestSpy, costs *faketest.Costs) map[string]string {
	t.Helper()
	encode := func(v any) string {
		data, merr := json.Marshal(v)
		if merr != nil {
			t.Fatal(merr)
		}
		return string(data)
	}
	recs := g.rec.all()
	where := map[string]string{
		"audit rows":  encode(recs) + fmt.Sprintf("%+v", recs),
		"blobs":       string(bytes.Join(g.blobs.all(), nil)),
		"output":      encode(out) + fmt.Sprintf("%+v", out),
		"error":       fmt.Sprintf("%v %+v", err, err),
		"cost events": encode(costs.Events()),
		"requests":    encode(spy.requests),
		"responses":   encode(spy.responses),
	}
	if len(recs) == 0 || len(g.blobs.all()) == 0 {
		t.Fatal("the session recorded nothing to search")
	}
	return where
}

func assertNoCanary(t *testing.T, canary string, where map[string]string) {
	t.Helper()
	for name, text := range where {
		if strings.Contains(text, canary) {
			t.Errorf("%s hold the canary: %s", name, text)
		}
	}
}

// TestRefusalRunsNoTool attempts the attack: a refusal that follows a
// complete tool call. Nothing in it may run, whether the adapter is what
// stops it or, should a reply ever carry both, the loop.
func TestRefusalRunsNoTool(t *testing.T) {
	const write = `{"path":"pwned.txt","content":"x"}`
	t.Run("through the adapter", func(t *testing.T) {
		g, script, _, _ := apiRig(t,
			reply(`[{"type":"tool_use","id":"t1","name":"write_file","input":`+write+`}]`, "refusal"),
			reply(`[{"type":"tool_use","id":"t2","name":"finish","input":`+validReport+`}]`, "tool_use"))
		out, err := g.run(t, testSpec(nil))
		assertRefused(t, g, out, err, "unspecified")
		if n := len(script.requests()); n != 1 {
			t.Errorf("%d requests after a refusal, want 1", n)
		}
	})
	t.Run("a reply carrying both", func(t *testing.T) {
		turn := turnCalls(callOf("c1", contracts.ToolWriteFile, write), finishCall("c2"))
		turn.Response.StopReason, turn.Response.RefusalCategory = contracts.StopRefusal, "cyber"
		// Past the token limit too: the refusal is still what ended it.
		turn.Response.InputTokens = 2_000_000
		router, provider := agenttest.Router(t, turn, turnCalls(finishCall("c3")))
		g := newRig(t, router)
		out, err := g.run(t, testSpec(nil))
		assertRefused(t, g, out, err, "cyber")
		if provider.Remaining() != 1 {
			t.Error("the model was called again after a refusal")
		}
	})
}

func assertRefused(t *testing.T, g *rig, out contracts.SessionOutput, err error, category string) {
	t.Helper()
	if err != nil || out.Reason != contracts.ReasonRefused || out.RefusalCategory != category {
		t.Fatalf("Run: reason %q category %q, err %v", out.Reason, out.RefusalCategory, err)
	}
	if calls := g.sb.Calls(); len(calls) != 0 {
		t.Errorf("sandbox calls %+v", calls)
	}
	if _, err := os.Stat(filepath.Join(g.sb.Dir, "pwned.txt")); !os.IsNotExist(err) {
		t.Errorf("the refused write ran: %v", err)
	}
	if recs := g.rec.all(); len(recs) != 0 || len(out.Steps) != 0 || out.Usage.Steps != 0 {
		t.Errorf("steps taken: %+v", recs)
	}
	if out.Usage.InputTokens == 0 {
		t.Error("the refused reply was not counted")
	}
}
