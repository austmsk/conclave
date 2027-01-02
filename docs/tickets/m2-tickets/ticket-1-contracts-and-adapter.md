# Ticket 1 — Contracts and the Anthropic adapter

**Status:** ready to build, 2026-12-30. The owner settled its four open decisions the same day (last section), and approved the exact `internal/contracts` diff on 2027-01-02, with decision 5.

**Requirements:** FR-I2 (provider differences stay in the adapter), FR-SEC7 and FR-SEC13 (nothing sensitive in errors or records), FR-SEC9 (budgets still hold), FR-SEC10 (the refusal is recorded), NFR-P6 (cost per call), NFR-R1 (runs in flight still replay), NFR-M9 · **Review list:** RL-6, RL-16 · **Decision to amend:** 0008 · **Design:** [`m2-design.md`](m2-design.md) sections 10.4 and 12

## Why this comes first

Everything here changes how a model behaves or what is recorded about it. Ticket 2 measures effort, cost and tokens per attempt, so it must measure the agent that later runs will use.

## Two pull requests, one session each

| Part | Contents | Depends on |
|---|---|---|
| **1a** | Every contract change and the migration; effort; thinking replay; refusals; the two missing size caps; the close-out docs | 0 |
| **1b** | Prompt caching, cache token recording, `task_budget` | 1a |

All contract changes are in 1a, so `internal/contracts` is reviewed by hand once. Fields that 1b fills stay zero until then.

## What the code check changed

Checked against `main` at `e9971de` and the Claude API docs on 2026-12-30. The first three differ from the design doc.

1. **A refusal needs no `workflow.GetVersion` gate.** Section 12 asks for one. `TaskWorkflow` already ends the task on any `failed` attempt and starts a new ordinal only after an `errored` one (`internal/workflow/task.go`, `route`). Recording a refusal as `failed/refused` therefore gives "no retry" with no new workflow command.
2. **`contracts.Message` alone cannot carry the thinking blocks.** The loop builds each assistant message from a `contracts.Response`, so `Response` needs the field too.
3. **Cache use is not stored anywhere.** `usageOf` adds cache reads and writes into `InputTokens`, and `cost_events` has no cache columns. Section 10.4 has ticket 2 count cache writes after the first step, which is impossible today.
4. **The input estimate would miss replayed content.** `estimateInputTokens` counts `Text` and `ToolCalls` only. Left alone, budget reservations would be too small on every turn after the first.
5. **Replay is safe with this loop.** The API can reject a request with a 400 if `system`, `tools` or an earlier message changed after a thinking block was produced. `cache_control`, `effort` and `max_tokens` do not count as changes. The loop only appends, and builds `system` and `tools` once.

---

## Part 1a

### Contract changes (review by hand)

The session shows this diff and waits for approval before writing anything that depends on it.

```go
// llm.go
type Message struct {
    // ...
    // ProviderContent is the assistant turn exactly as the provider sent
    // it. Only the adapter that wrote it reads it; any other adapter uses
    // Text and ToolCalls. It can hold model reasoning, so it is never
    // logged or persisted.
    ProviderContent json.RawMessage `json:"-"`
}

type Response struct {
    // ...
    ProviderContent json.RawMessage `json:"-"`
    RefusalCategory string // set only when StopReason is StopRefusal
}

const StopRefusal StopReason = "refusal"

// attempt.go
const ReasonRefused FailureReason = "refused" // the provider declined; State is failed
// Attempt gains RefusalCategory string

// session.go: SessionOutput gains RefusalCategory string

// report.go
type Provenance struct {
    // ...
    Effort     string `json:"effort,omitempty"`      // "" is the provider's default
    TaskBudget int    `json:"task_budget,omitempty"` // tokens; 0 is not sent (decision 2)
}

// record.go: CostEvent and report.go: Usage gain (decision 3)
//   CacheWriteTokens, CacheReadTokens int
// Both are already included in InputTokens, whose meaning does not change.

// task.go
type Constraints struct {
    // ...
    MaxChangedFiles int   `json:"max_changed_files"`
    MaxDiffBytes    int64 `json:"max_diff_bytes"`
}
```

### Migration `00012`

- `attempts`: `effort text`, `task_budget bigint`, `refusal_category text`, all nullable. A CHECK allows `refusal_category` only when `reason = 'refused'`.
- `cost_events` and `attempts`: `cache_write_tokens` and `cache_read_tokens`, `bigint NOT NULL DEFAULT 0`, not negative (decision 5). Rows from before the migration read 0, which is true: caching was never requested.

### Effort

- `llm.RoleRoute` gains `effort`: `low`, `medium`, `high`, `xhigh`, `max`, or absent. Anything else fails at startup.
- The router passes it to the adapter, which sends `output_config.effort`, and copies it into `Provenance`. It applies to every model in the role's chain.
- `PrepareAttempt` records it on the attempt row. Absent is stored as NULL.
- `deploy/router.yaml` sets `effort: high` for the implementer. That is the current default of the Fable model it routes to, so production does not change. Other roles leave it out. Ticket 2 chooses the benchmark's value.

### Thinking replay

- The adapter keeps the reply's `content` array as raw JSON, wraps it with its own provider name, and returns it as `ProviderContent`. The loop copies it onto the assistant message and never reads it.
- When encoding, the adapter sends that array back unchanged if the wrapper names it. Otherwise it builds blocks from `Text` and `ToolCalls`, as today.
- `Text` and `ToolCalls` are still filled in. The audit trail and the loop use them.
- `estimateInputTokens` counts `ProviderContent` when a message has it, **instead of** `Text` and `ToolCalls`, so nothing is counted twice.
- `PRWriterRepair` is unchanged. It rebuilds the reply as text, which drops all of that turn's thinking, and the API accepts that.

### Refusals

- `stop_reason: "refusal"` becomes `StopRefusal`, a normal response and not an error. **The reply's content is discarded**, because a refusal can follow a complete tool call that must not run.
- The category comes from `stop_details.category`. A null one is `unspecified`, and one that does not match `^[a-z0-9_]{1,64}$` is `other`. An unknown but well-formed category is kept. `explanation` is dropped: it is provider text that could quote the request.
- The agent loop checks for a refusal before anything else in the reply, and ends the session with `ReasonRefused` and no error. `RunAttempt` records `failed/refused` with the category.
- `TaskResult`, `AttemptOutcome` and `AttemptRef` carry the category. `AttemptRef` needs it because an attempt that had already finished when `PrepareAttempt` ran takes its outcome from there. The feature request's reason becomes `attempt_failed:refused:<category>`, and the status comment says the model declined. Today it would say the attempt "did not pass the gates".
- `/continue` still works on a refused task. Only the automatic retry is ruled out.
- A refusal of the `pr_writer` fails that activity permanently, with the category in the error. It does not use the repair call.
- **Every refusal is charged from its reported usage.** The API does not bill some of them (for example `cyber` before any output), and no field says which. Charging all of them can overstate cost and never understates it.

### Size caps

- `Policy.Constraints` fills both new fields, and `writeConstraints` states each when it is positive: files touched, binary ones included, and bytes of the raw diff.
- The prompt version becomes `implementer-v3`. It also marks the attempts made after effort, replay and refusal handling landed.

### Close-out docs

- `scope-and-requirements.md`: the two confirmed success-criteria changes in design section 2.
- `m1-exit-checklist.md`: a dated note pointing at that wording.
- `m2-design.md`: in section 12, correct the `GetVersion` line and the contract table; in section 10.4, say that recording the task budget is a contract change; in section 13, split ticket 1 into 1a and 1b, and add a streaming ticket that must land before any run above `high` effort.
- Decision 0008: a dated amendment covering effort, replay and refusals, and narrowing its streaming rule (decision 4). 1b adds caching and the task budget to it.

### Tests for 1a

New names are proposals. Existing tests are marked.

| Behaviour | Test |
|---|---|
| Effort is sent under `output_config`, and the field is absent when unset | anthropic `TestRequestWireFormat` (existing, new golden files) |
| An unknown effort fails startup | llm `TestLoadConfigRejects` (existing, new case) |
| Effort reaches `Provenance` and the attempt row; absent is NULL | llm `TestEffortReachesProvenance`; store `TestCreateAttempt` (existing) |
| Thinking, `redacted_thinking`, text and tool blocks go back byte for byte, in order | anthropic `TestAssistantContentReplayedUnchanged` |
| Content another adapter wrote is ignored in favour of `Text` and `ToolCalls` | anthropic `TestForeignProviderContentIgnored` |
| The loop never edits, reorders or removes an earlier message, `system` or `tools`: each request extends the one before | agent `TestHistoryIsAppendOnly` |
| A canary in a thinking block reaches no log, error, audit row or attempt record | agent `TestCanaryInThinkingNotPersisted` |
| The estimate counts replayed content once | llm `TestEstimateCountsProviderContentOnce` |
| Refusals: known, unknown, null and malformed categories; `explanation` never appears | anthropic `TestRefusalDecoded`; the refusal case leaves `TestRejectedReplyReportsUsage` |
| **Attack:** a refusal carrying a complete tool call runs nothing | agent `TestRefusalRunsNoTool` |
| A refused attempt is `failed/refused`, its category recorded and its spend charged | activity `TestRunAttemptRefused` |
| A refused task gets one attempt, then `needs_attention` with the category | workflow `TestOutcomeTable` (existing, new case) |
| The status comment says the model declined | workflow `TestStatusCommentNamesReason` (existing, new case) |
| A refused `pr_writer` makes one call | activity `TestWritePullRequestRefused` |
| All three caps are stated; a plan without the new fields states only the line cap | agent `TestTaskMessageStatesConstraints` (existing, new cases) |
| The database refuses a refusal category on an attempt that was not refused | store `TestRefusalCategoryNeedsRefusedReason` |
| A refusal found already recorded by `PrepareAttempt` keeps its category | workflow `TestPreparedRefusalKeepsCategory` |
| Runs in flight still replay | workflow `TestReplayMidAttempt`, `TestReplayDetectsRerun` (existing, fixtures unchanged) |

---

## Part 1b

### Prompt caching

- When a request has tools, the adapter sends `system` as a text block with `cache_control: {"type": "ephemeral"}`, which caches the tools and system prompt together, plus the same field at the top level, which follows the growing conversation. Both use the 5-minute default.
- **A request without tools is not cached.** The `pr_writer` normally makes one call, so it would pay the 1.25× write price for an entry nobody reads.
- `usageOf` fills the cache token fields and `store.Settle` writes them. The agent loop totals them for the session, and `FinishAttempt` writes the totals to the attempt row. `cost_usd` is already right, because `costUSD` prices each kind separately.
- Token caps do not change: a cached token still counts in full against the attempt and feature request budgets. Caching saves dollars, not budget.

### Task budget

- `llm.RoleRoute` gains `task_budget`, in tokens. Absent sends nothing. A value under 20,000, the API's minimum, fails at startup.
- When it is set, the adapter sends `output_config.task_budget` as `{"type": "tokens", "total": N}` with the beta header `task-budgets-2026-03-13`. It never sends `remaining`, because the loop resends its full history and the API keeps the count.
- When it is not set, neither the field nor the header is sent.
- It is recorded in `Provenance` and on the attempt. **No deploy file sets it in this ticket.**

**For ticket 2:** the API counts each token once, but `attempts.input_tokens` counts the history again on every call. Sizing the budget from that column would make it many times too large. Use output tokens plus the tokens of tool results. Too small a budget can make the model stop early or decline the task.

### Tests for 1b

| Behaviour | Test |
|---|---|
| With tools: a marker on `system` and one at the top level. Without tools: neither | anthropic `TestRequestWireFormat` (existing, new golden files) |
| Cache tokens reach `cost_events`, and `input_tokens` still includes them | llm `TestCostRecording` (existing); store `TestSettleRecordsCacheTokens` |
| A session's cache tokens are totalled and reach the attempt row | agent `TestSessionTotalsCacheTokens`; store `TestFinishAttemptRecordsCacheTokens` |
| A repeated settle still counts once | store `TestSettleIsIdempotent` (existing) |
| Cached tokens count in full against the attempt budget | llm `TestCachedTokensCountAgainstBudget` |
| The budget and its header are sent together or not at all, and never with `remaining` | anthropic `TestTaskBudgetWireFormat` |
| A budget under 20,000 fails startup | llm `TestLoadConfigRejects` (existing, new case) |
| The budget reaches the attempt row | store `TestCreateAttempt` (existing) |

### Live check, run by the owner after 1b merges

No test may call a real provider, so the fakes cannot show that the API accepts these requests. Run one small issue through the dev stack on Haiku 5.5, then one on the implementer's own model, because models differ in how strictly they check replayed thinking. This costs real money, and the design doc's estimate does not include it.

It passes when:

- no call returns a 400;
- `cost_events.cache_read_tokens` is above zero from the second call on;
- the attempt row shows the configured effort.

Before running it, confirm that both cache prices are set in the local `router.yaml`. A missing one is charged at the plain input price, which undercounts writes.

---

## Out of scope

- Streaming (decision 4), the 1-hour cache lifetime, and server-side fallbacks, which decision 0008 rules out.
- Choosing the effort or `task_budget` value: ticket 2.
- Raising `MaxWallClock` or the 2,000,000-token attempt cap. Replayed thinking adds input to every step, so ticket 2 should watch for more `token_limit` stops.
- Per-task images, exported gate staging and the per-test JUnit parser: ticket 2 onward.

## Done when

- Both parts are merged, each with `make check` passing, its guide page written, and its pull request naming the test for each requirement and how RL-6 and RL-16 hold.
- The replay fixtures are unchanged, and there is no new `GetVersion` call and no new dependency.
- The live check has passed, with its cost recorded in the guide page.

## Owner decisions, 2026-12-30

1. **Ticket 1 is split into 1a and 1b.** The design doc has one ticket. Together they are too much for one session and one review.
2. **`TaskBudget` goes in `Provenance`.** Section 10.4 says attempts carry the value in their provenance and also that no contract change is needed. Both cannot hold.
3. **Cache tokens are recorded on `CostEvent` and `Usage`.** Without them, ticket 2 cannot tell whether caching works or whether the 5-minute lifetime is enough.
4. **Streaming is its own ticket, before anything runs above `high` effort.** Ticket 2 compares `medium` and `high`. Decision 0008 said streaming comes before effort is raised at all, because a non-streamed call is limited to ten minutes. The Milestone 1 trials ran Fable 5.2 at its default of `high`, with turns of one to three minutes, so `high` is known to fit. The 0008 amendment records the narrower rule.
5. **Cache tokens are also recorded on `attempts`** (2027-01-02). `Attempt` embeds `Usage`, so with columns on `cost_events` alone every attempt read from the database would show zero cache tokens.
