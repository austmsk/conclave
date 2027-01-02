package activity

import (
	"bytes"
	"encoding/json"
	"log"
	"log/slog"
	"strings"
	"testing"

	"go.temporal.io/sdk/testsuite"
)

// TestThinkingNotLogged: model reasoning replayed between turns is in no
// log line, from the activity's logger or the process's default one. The
// second model call fails, so the activity does log a warning.
func TestThinkingNotLogged(t *testing.T) {
	const canary = "canary_logged_thinking_91ab"
	read := ReadFileTurn("NOTES.md")
	read.Response.ProviderContent = json.RawMessage(`{"provider":"anthropic","content":[{"type":"thinking","thinking":"` + canary + `"}]}`)
	f := newFixture(t, read) // no second turn: the next model call fails
	f.sandboxes.files["NOTES.md"] = "notes"
	task, ref, ap := f.attempt()

	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	// SetDefault also redirects the log package, and setting the previous
	// logger back does not undo that, so its output is restored by hand.
	previous, output, flags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(logger)
	t.Cleanup(func() {
		slog.SetDefault(previous)
		log.SetOutput(output)
		log.SetFlags(flags)
	})
	var suite testsuite.WorkflowTestSuite
	suite.SetLogger(logger)
	env := suite.NewTestActivityEnvironment()
	env.RegisterActivity(f.a)
	_, err := env.ExecuteActivity(f.a.RunAttempt, f.runInput(task, ref, ap))
	f.must(err)

	requests := f.model.Requests()
	if len(requests) != 2 || !strings.Contains(string(requests[1].Messages[1].ProviderContent), canary) {
		t.Fatal("the canary was never replayed, so the test proves nothing")
	}
	if !strings.Contains(logs.String(), "attempt errored") {
		t.Fatalf("the warning was not captured:\n%s", logs.String())
	}
	if strings.Contains(logs.String(), canary) {
		t.Errorf("a log line holds the canary:\n%s", logs.String())
	}
}
