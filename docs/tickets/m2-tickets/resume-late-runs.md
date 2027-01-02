# Ticket: `conclave resume` cancels every run started during the halt

**Found 2027-01-02,** when `TestHaltAgainstLiveTemporal` failed in CI on PR #55. `resume` is meant to cancel every workflow started during the halt unless `-keep` is passed, "so nothing you didn't see starts on its own" (`docs/runbooks.md`). It can miss some. A missed run stays open and starts work as soon as a worker does, and neither the terminal nor the alert mentions it.

**Requirements:** FR-SEC11 (kill switch), FR-SEC31 (the resume alert's counts) · **Review list:** none · **Decision to amend:** 0015 · **Depends on:** PR #55, which changed the live test this ticket edits.

## The problem

`resume` (`cmd/conclave/killswitch.go`) lists the open runs once, asks the owner to type the halt's ID, cancels what it listed, then clears the halt. Two kinds of run are missed:

1. **A run started after the listing.** A label applied while the owner reads the list and types the ID starts a run that is never looked for.
2. **A run started just before the listing.** Temporal's listing trails a start. Measured on 2027-01-02 against the test server: with 60 starts back to back, the first listing missed the new run 55 times, and the longest wait until it was listed was 0.4 s. With one start a second it missed none of 30. So it depends on load.

Hiding the new run from `resume`'s one listing reproduces the CI failure exactly: `waiting for 0 open runs: last saw 2`.

`halt` already allows for the second case: `drainRuns` ends only after two empty listings in a row. `resume` can't reuse it, for two reasons:

- **Cancelled runs stay open.** No worker runs during a halt, so nothing processes the cancellation until workers start again. Waiting for an empty list would wait until the timeout.
- **`k.drain` is zero in `resume`.** The `-drain` flag belongs to `halt` only.

## Design: check again after the halt is cleared

A run counts as started during the halt if it started after the halt was recorded and no later than the clear. That end point exists only once the clear is recorded, so the last check must come after it. Checking again before the clear would only make the gap smaller.

`resume` becomes:

1. List the late runs, print them and ask for confirmation, as now.
2. Cancel the listed runs, as now. If the clear then fails, the halt still stands.
3. Clear the halt and unpause the reaper, as now. Keep the clear event's time, `cleared.Since`.
4. **New: settle.** List the open runs again and take those with `st.Since < Start <= cleared.Since` that have not been handled. Print each one, and cancel it unless `-keep` was passed. Repeat every `poll` until two listings in a row show nothing unhandled.
5. Raise the resume alert, with counts that include step 4.
6. Print "start the workers again" last, so the owner isn't told to start a worker before the late runs are cancelled.

Details that are decided:

- **Runs started after the clear are left alone.** They are ordinary work.
- **Runs found in step 4 need no second confirmation.** The owner has already confirmed the rule, and cancelling is the safe direction. With `-keep` they are printed and counted as kept.
- **Settling has its own limit,** a constant of 30 seconds beside `listPoll` in `main.go`. A failed listing or cancel is printed and tried again on the next poll, and a failed listing does not count as a quiet one.
- **A settle that does not finish is reported, never silent.** The halt stays cleared and the alert is still raised, and says the check did not finish. `resume` then exits non-zero and tells the owner not to start the workers, and to run `conclave halt` and then `resume` again. Running `resume` alone would only say "not halted".
- **Ctrl-C after the clear does not skip steps 4 and 5.** They run on `context.WithoutCancel` with their own timeouts. Otherwise the longer wait would give an interrupt more time to suppress the alert that reveals a resume the owner didn't run.

## Where it changes

| Area | Files |
|---|---|
| Resume | `cmd/conclave/killswitch.go`: `resume`, and a new settle step that reuses `cancelRoots` and its `done` map. Split `resume` if it trips the complexity limits |
| The limit | `cmd/conclave/main.go`, `wiring.go` |
| Alert | `internal/alert/alert.go`: `Resumed` can say the check did not finish |
| Tests | `cmd/conclave/killswitch_test.go`, `live_test.go`, and the alert package's tests. The fake `clearHalt` must set `Since` to the time of the clear; today it keeps the halt's |
| Docs | `docs/runbooks.md` (Resume), the 10a guide page, the FR-SEC11 row in `m1-exit-checklist.md`, and a dated amendment to decision 0015 |

## Tests

All are in `cmd/conclave` unless marked.

| Behaviour | Test |
|---|---|
| A run missing from the first listing, and listed after the clear, is cancelled and counted | `TestResumeCancelsRunListedLate` |
| A run started while the owner was confirming is cancelled | `TestResumeCancelsRunStartedWhileConfirming` |
| A run started after the clear is left alone | `TestResumeLeavesRunsAfterClear` |
| Cancelled runs that stay open, as they do with no worker, don't hold the settle until its limit and are cancelled once | `TestResumeDoesNotWaitForCancelledRuns` (uses the fake's `sticky`) |
| With `-keep`, a run found late is printed, kept and counted | `TestResumeKeep`, a new case |
| Listings or cancels that keep failing after the clear: the halt is cleared, the alert is raised and says so, and `resume` returns an error | `TestResumeReportsUnfinishedSettle`; alert package, a `Resumed` case |
| An interrupt after the clear still settles and raises the alert | `TestResumeInterruptedAfterClear` |
| The order of steps, with the alert after the settle | `TestResumeConfirmsBeforeChangingAnything`, updated |
| Without confirmation, nothing changes | `TestResumeRefusedLeavesHaltStanding`, unchanged |
| Against a real server, a run started immediately before `resume` is cancelled | `TestHaltAgainstLiveTemporal`: remove the wait before `resume` that PR #55 added, and wait on the run's own status instead of the listing |

The live test can pass without ever hitting the delay, so the first test, with a fake listing, is the proof.

## Out of scope

- **`halt`'s drain.** A run that starts during the halt and slips past its two empty listings is one that `resume` now cancels.
- **Refusing a label during a halt.** The webhook server has no database access, by decision 0015.

## Known limits to record

- **The wait is a margin, not a guarantee.** Two quiet listings one second apart cover the delay measured here. Temporal gives no upper bound, so a listing that trails by more than that can still miss a run.
- **Two clocks are compared.** The halt's times come from Postgres and a run's start time from Temporal. They share one machine today. If they are ever split, clock skew moves both ends of the range.

## Done when

- Every run started between the halt and the clear, and listed before the settle ends, is cancelled, or is kept and named under `-keep`.
- The printed counts and the alert's counts include runs found after the clear.
- No migration, no contract change, no workflow change and no new dependency.
- The docs above are updated, the ticket's guide page is written from `docs/guide/tickets/_template.md`, and `make check` passes.
- The PR lists each requirement ID with its test.
