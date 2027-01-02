# Ticket M2-1a — Effort, thinking replay, refusals and size caps

**Status:** in review · **Spec:** [`ticket-1-contracts-and-adapter.md`](../../tickets/m2-tickets/ticket-1-contracts-and-adapter.md), part 1a · **Requirements:** FR-I2, FR-SEC7, FR-SEC9, FR-SEC10, FR-SEC13, NFR-P6, NFR-R1, NFR-M9 · **Review list:** RL-6, RL-16 · **Decision:** [0008](../../decisions/0008-provider-adapters-on-net-http.md), amendment of 2027-01-02

## In one paragraph

Four things change in how the implementer talks to its model. Its route can set a reasoning **effort**, and each attempt records it. The model gets its own earlier **thinking** back on every turn instead of losing it. A model that **declines** the task is recorded as having declined, with a category, and is not asked again automatically. And the agent is told all three **size caps** the diff gate enforces, not just one. This part also holds every contract change and the migration for ticket 1. Prompt caching and the task budget are part 1b.

## Why it exists

Ticket 2 measures the agent, so the agent has to be the one later runs will use. Before this, an unset effort silently took a default that differs by model, the adapter threw thinking away, a refusal looked like a provider fault, and a diff could fail a cap nobody had mentioned.

RL-6 warns that adapter bugs look like strange agents, which is why replay is tested on the bytes sent. RL-16 is why the routing change adds no workflow command.

## How it works

**Effort.** `llm.RoleRoute.Effort` comes from `router.yaml`: `low`, `medium`, `high`, `xhigh`, `max`, or absent. Anything else stops startup. The router passes it to every model in the role's chain and copies it into `Provenance`. The adapter sends `output_config.effort`, or no such field when it is absent. `PrepareAttempt` writes it to `attempts.effort`, where NULL means "none sent, the provider's default applied". `FinishAttempt` then corrects it to the effort that actually ran, as it does the model, because the configuration can change between the two. An attempt whose worker died mid-run is finished without that correction, so it keeps the prepared effort and model; don't read either from such a row.

**Thinking replay.** One turn goes like this:

1. The adapter decodes the reply's text and tool calls as before. It also keeps the raw `content` array, wrapped as `{"provider":"anthropic","content":[...]}`, in `ProviderContent`.
2. The agent loop copies `ProviderContent` onto the assistant message. It never looks inside.
3. On the next request, `replayContent` checks the wrapper's name and sends the array back as it came. `marshalUnescaped` turns off the HTML escaping that `json.Marshal` would apply to it.

If the wrapper names another provider, the turn is built from `Text` and `ToolCalls`. The same happens when `replayable` says the API would refuse the turn: a thinking block with no signature, which a reply cut off by `max_tokens` can leave, or an empty text block. `estimateInputTokens` counts the replayed content instead of the text and calls, so budget reservations are neither too small nor doubled.

`ProviderContent` can hold model reasoning, so it is never logged or stored. Its contract fields are tagged `json:"-"`.

**Refusals.** From the API to the owner:

1. `stop_reason: "refusal"` becomes `StopRefusal`, a normal reply. The content is dropped without being decoded, because a refusal can follow a complete tool call. `refusalCategory` reads the category: `unspecified` if there is none, `other` if it is not a short code. The provider's explanation is never read.
2. The router charges it like any other reply and tries no fallback.
3. The loop checks for it before anything else in the reply and ends the session with `ReasonRefused`.
4. `FinishAttempt` records `failed/refused` and `attempts.refusal_category`.
5. `TaskWorkflow` already ends a task on any `failed` attempt, so there is no second attempt. The category travels through `AttemptOutcome`, or `AttemptRef` if the attempt had already finished, into `TaskResult`.
6. The feature request stops with `attempt_failed:refused:<category>` (`RefusedReason`), and the status comment says the model declined. `/continue` still starts a new attempt.

A `pr_writer` that declines fails its activity for good, with the category in the error and no repair call.

**Size caps.** `Policy.Constraints` now fills the file and byte caps, and `writeConstraints` states each one that is positive. A plan approved before this change has neither, so its agent is told only the line cap. The prompt version is `implementer-v3`, which also marks attempts made with effort, replay and refusal handling in place.

## Where to look

| File | What's in it |
|---|---|
| `internal/llm/anthropic/anthropic.go` | `replayContent`, `replayable`, `marshalUnescaped`, `refusalCategory`, `outputConfig` |
| `internal/llm/config.go`, `router.go`, `estimate.go` | `RoleRoute.Effort` and its check; what the router copies; `turnBytes` |
| `internal/agent/loop.go` | `turn`, `refused` |
| `internal/agent/prompt.go`, `role.go` | `writeConstraints`, `implementer-v3` |
| `internal/store/work_attempt.go` | `CreateAttempt` (effort), `FinishAttempt` and `checkFinish` (the effort that ran, refusal category) |
| `internal/store/migrations/00012_model_settings_and_cache_tokens.sql` | Every column for 1a and 1b, and the refusal CHECK |
| `internal/activity/types.go`, `status.go`, `delivery.go` | `RefusedReason`, `describeRefusal`, the `pr_writer` refusal |
| `internal/workflow/task.go`, `feature.go` | `route`, `failedReason` |

## What the tests prove

- **Effort.** It is sent under `output_config`, or left out (anthropic: `TestRequestWireFormat`). An unknown level stops startup (llm: `TestLoadConfigRejects`). It reaches `Provenance` (llm: `TestEffortReachesProvenance`) and, from the route, the attempt row, with absent stored as NULL (activity: `TestPrepareAttemptRecordsEffort`; store: `TestCreateAttempt`). If the configuration changed before the attempt ran, the row ends with the effort that ran (activity: `TestRunAttemptRecordsEffortThatRan`; store: `TestFinishAttemptCorrectsEffort`). The deployed implementer route sets `high` (llm: `TestDeployedConfig`).
- **Replay (RL-6).** Thinking, redacted thinking, text and tool blocks go back byte for byte (anthropic: `TestAssistantContentReplayedUnchanged`). Another adapter's content is ignored (`TestForeignProviderContentIgnored`), and a turn the API would refuse is rebuilt (`TestUnreplayableTurnIsRebuilt`). Each request only extends the one before (agent: `TestHistoryIsAppendOnly`). Replayed content is counted once (llm: `TestEstimateCountsProviderContentOnce`).
- **Nothing leaks.** A canary in a thinking block reaches the next request and no audit row, blob, output, error or cost event (agent: `TestCanaryInThinkingNotPersisted`), nor the database (activity: `TestRunAttemptRefused`), nor the worker's log when an attempt fails (`TestThinkingNotLogged`).
- **Refusals.** Every shape of `stop_details` gives a safe category and never the explanation (anthropic: `TestRefusalDecoded`). The attack, a refusal carrying a complete tool call, runs nothing (agent: `TestRefusalRunsNoTool`). No fallback is tried (llm: `TestRefusalTriesNoFallback`). The attempt is `failed/refused`, categorised and charged (activity: `TestRunAttemptRefused`; store: `TestFinishAttemptRecordsRefusal`), and the database refuses a category on any other attempt (store: `TestRefusalCategoryNeedsRefusedReason`).
- **Routing (RL-16).** A refused task gets one attempt (workflow: `TestOutcomeTable`), keeps its category when already recorded (`TestPreparedRefusalKeepsCategory`), and can be continued by the owner (`TestContinueAfterRefusal`). Runs in flight replay on unchanged fixtures (`TestReplayMidAttempt`, `TestReplayDetectsRerun`).
- **What the owner reads.** Workflow: `TestStatusCommentNamesReason`; activity: `TestStatusCommentSaysModelDeclined`. A refused `pr_writer` makes one call (activity: `TestWritePullRequestRefused`).
- **Size caps.** All three are filled and stated, and an old plan states only the line cap (gate: `TestPolicyConstraints`; agent: `TestTaskMessageStatesConstraints`).

## Left open

- **No test calls the real API.** The fakes cannot show that it accepts replayed thinking. The owner's live check after 1b does.
- **A cut-off reply with nothing but unsigned thinking still ends the attempt as `provider_error`.** There is no text, call or replayable content to send back, so the next request is refused before it leaves the adapter. Before this ticket every thinking-only reply ended that way.
- **A reply with only signed thinking is unverified.** It is now replayed, followed by the "call finish" reminder. The API's documentation says a request may not *end* with a turn whose last block is thinking, and to add a user message after it, which the loop does. It does not say outright that such a turn is accepted. The live check should look for it; if the API refuses, the attempt ends as `provider_error`, as before.
- **Literal U+2028 and U+2029 characters are sent as `\u2028` and `\u2029`.** Go's encoder always escapes them. They decode to the same string.
- **Refusals can be over-charged.** The API does not bill some of them, and no field says which.
- **Nothing stops a route above `high` effort**, though streaming should come first (decision 0008, amendment of 2027-01-02).
- **Empty until 1b:** the cache token columns and `attempts.task_budget`.

## Check your understanding

1. Why does `Response` need `ProviderContent` as well as `Message`?
2. A refusal arrives after a complete `write_file` call. Name the two places that each stop it from running.
3. Why does a refused task get no second attempt, although no routing rule was added for it?
4. What does a NULL `attempts.effort` tell you, and what does it not?
5. The router falls back to a model from another provider halfway through a session. What happens to the earlier thinking?
