# Ticket M2-0 — `/continue` replaces `/retry`

**Status:** in review · **Spec:** [`continue-command.md`](../../tickets/m2-tickets/continue-command.md) · **Requirements:** FR-S11, FR-S12, FR-SEC10 · **Review list:** RL-9

## In one paragraph

The owner now types `/continue` to move a feature request out of `needs_attention`. It does exactly what `/retry` did: re-check the budget caps, then carry on in the phase the run left, keeping every attempt and its cost. `/retry` still works, but nothing the platform writes mentions it. Inside the system the command is still called `retry`.

## Why it exists

"Retry" suggests starting over, and the command never did that (decision [0009](../../decisions/0009-budget-caps-route-to-needs-attention.md)). FR-S11 names the commands, FR-S12 has the status comment list them, and FR-SEC10 has each one audited, so all three had to agree on the new word. RL-9 had to keep holding: a command that doesn't fit the status gets a reply and changes nothing.

## How it works

The rename happens only where text enters and leaves the platform.

1. **In.** `ParseCommand` matches `/continue` and `/retry`. `commandOf` maps both to `github.CommandRetry`. From here on nothing knows which one was typed.
2. **Inside.** `CommandRetry`'s value is still `"retry"`. `workflow.SignalName` uses it as the signal, and `RecordCommand` stores it in `commands.command`. The command table, the cap check and the resume are untouched.
3. **Out.** `CommandName.Word` returns `continue` for `CommandRetry` and the wire name for every other command. `commandSpan` puts it in backticks, and the replies, `/help` and the status comment's command list use it. The fixed sentences ("`/continue` continues there") and the `pause` alert's owner action are written out. A comment that typed `/retry` is answered as `/continue`.

A comment with arguments, such as `/continue please`, is malformed under either spelling, as it was before. It gets no reply; the receiver logs the reason `malformed_command`, never the text.

**Deploy order: the server first, then the worker.** `cmd/server` parses the command and `cmd/worker` writes the text that names it. A new worker beside an old server would tell the owner to type `/continue`, and the old server would ignore it with no reply and no audit row. `/retry` works in any order. The steps are in the [runbook](../../runbooks.md#deploy-a-new-version).

**Why the inside keeps `retry`.** A run already waiting in `needs_attention` listens on the `retry` signal, and the audit table's CHECK allows `retry`. Keeping the name avoids a version gate, a migration and new replay fixtures (decision [0013](../../decisions/0013-commands-and-status-surface.md), amendment of 2026-12-27).

## Where to look

| File | What's in it |
|---|---|
| `internal/github/command.go` | `CommandRetry`, `Word`, `commandOf`, `commandLine`, `ParseCommand` |
| `internal/activity/status.go` | `commandSpan`, and every reply and status comment sentence |
| `internal/alert/alert.go` | `BudgetCap`, whose owner action names `/continue` |
| `internal/workflow/types.go` | `SignalName`, and why it is the wire name |

## What the tests prove

- `/continue` and `/retry` parse to the same command. Arguments after either are refused. `/continued`, `/continue-now` and `/Continue` are not commands (github: `TestParseCommand`). Every word the platform shows parses back to its own command (`TestCommandWord`).
- Both spellings reach a running workflow as `CommandRetry` (`TestContinueSignalsRetry`). From anyone but the owner, neither is dispatched (`TestContinueFromNonOwnerTriggersNothing`).
- After a raised cap, a run continues at ordinal 2 whichever spelling was typed (workflow: `TestRetryAfterCapRaised`).
- `/help` lists the valid commands in the table's order, with `continue` as the word in `needs_attention` (`TestHelpListsValidCommands`, `TestValidCommandsOrder`).
- Outside `needs_attention` it gets a "not valid" reply and changes nothing (`TestInvalidCommandPerLiveStatus`, `TestCommandApplies`). It is audited as `retry` with the owner's actor (`TestEveryCommandAudited`).
- The status comment and every reply name `/continue` and never `/retry` (activity: `TestOwnerTextNamesContinue`). So does the budget-cap alert (alert: `TestRaiseOpensIssue`).
- Each command's signal is pinned to its literal name, `retry` for this one, so a rename cannot strand a waiting run (workflow: `TestSignalNames`).
- Runs started before the change still replay, on unchanged fixtures (workflow: `TestReplayMidAttempt`, `TestReplayDetectsRerun`).

## Left open

- **Two names for one command.** Audit queries and the Temporal UI say `retry`. A full internal rename is a later decision, if the split proves confusing.
- **Old comments keep their text.** A reply or alert posted before this change still says `/retry`, which still works. A status comment picks up the new word at its next edit.

## Check your understanding

1. The owner types `/retry` while a plan awaits approval. What does the reply call the command, and what does the audit row call it?
2. What would break for a run already in `needs_attention` if `SignalName` returned `continue`?
3. Why does the webhook server not know which signal name an open run expects?
4. Which one function decides the word the owner reads, and which one maps the word they type?
