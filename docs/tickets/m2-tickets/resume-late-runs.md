# Ticket: `conclave resume` finds every run started during the halt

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

1. List the late runs, print them and ask for the halt's ID, as now.
2. Cancel the listed runs unless `-keep` was passed, as now. If the clear then fails, the halt still stands.
3. Clear the halt and unpause the reaper, as now. Keep the clear event's time, `cleared.Since`.
4. **New: the second check.** List the open runs again and collect those with `st.Since < Start <= cleared.Since` that step 1 did not show. Repeat every `poll` until two listings in a row show nothing new. This step cancels no run the owner has not seen.
5. Raise the resume alert. It gives the counts for the first list, and says how many more runs the second check found and that they are waiting for a decision.
6. **New: one question.** If step 4 found any, print them together and ask once. Typing `keep` keeps them. Anything else cancels them.
7. Print what was cancelled and kept, then "start the workers again", last.

*Decided by the owner, 2027-01-02:*

- **Runs the second check finds are not cancelled without asking.** The owner has not seen them, and may want one. A late run cannot do any work while the workers stay stopped, so the question says not to start them until it is answered.
- **The alert comes after the second check and before the question.** If it waited for the answer, anyone who ran `resume` could hold it back by leaving the prompt open. The answer itself is therefore printed in the terminal only.
- **Ctrl-C after the clear does not skip the second check or the alert.** They run on `context.WithoutCancel` with their own timeouts.

Details that follow from those:

- **No answer means cancel.** An empty line, any other text, end of input, or Ctrl-C at the question cancels the runs, so nothing is left running by accident. An interrupt earlier in steps 3 to 5 skips the question and cancels them too. The question must watch the original context, because reading stdin does not return on Ctrl-C by itself.
- **With `-keep` there is no question.** The runs are printed and kept, and the alert counts them as kept.
- **With nothing found there is no question,** and the alert reads as it does today.
- **A run from the first list whose cancel failed is tried again in step 4 without asking.** The owner has already confirmed it. It must not appear in the question.
- **Runs started after the clear are left alone.** They are ordinary work.
- **The second check has its own limit,** a constant of 30 seconds beside `listPoll` in `main.go`. A failed listing is printed and tried again on the next poll, and does not count as a quiet one. Cancelling after the question has the same limit and also retries.
- **A step that does not finish is reported, never silent.** The halt stays cleared. If the second check did not finish, the alert is still raised and says so, and the question covers whatever was found. If a cancel after the question fails, the terminal names the run. Either way `resume` exits non-zero and tells the owner not to start the workers, and to run `conclave halt` and then `resume` again. Running `resume` alone would only say "not halted".

## Where it changes

| Area | Files |
|---|---|
| Resume | `cmd/conclave/killswitch.go`: `resume`, the second check and the cancel after the question, reusing `cancelRoots` and its `done` map. Split `resume` if it trips the complexity limits |
| The question | `cmd/conclave/confirm.go`, and a new injected function on `killSwitch` beside `confirm`. Like `confirm`, a nil one never keeps a run |
| The limit | `cmd/conclave/main.go`, `wiring.go` |
| Alert | `internal/alert/alert.go`: `Resumed` can say how many runs are waiting for a decision, and that the check did not finish |
| Tests | `cmd/conclave/killswitch_test.go`, `live_test.go`, and the alert package's tests. The fake `clearHalt` must set `Since` to the time of the clear; today it keeps the halt's |
| Docs | `docs/runbooks.md` (Resume), the 10a guide page, the FR-SEC11 row in `m1-exit-checklist.md`, and a dated amendment to decision 0015 |

## Tests

All are in `cmd/conclave` unless marked.

| Behaviour | Test |
|---|---|
| A run missing from the first listing, and listed after the clear, is found, asked about, and cancelled when the answer is not `keep` | `TestResumeAsksAboutRunListedLate` |
| A run started while the owner was typing the ID is found | `TestResumeFindsRunStartedWhileConfirming` |
| Typing `keep` keeps the late runs. An empty line, other text, end of input and an interrupt each cancel them | `TestLateRunsAnswer`, one case each |
| Several late runs give one question; none gives no question | `TestResumeAsksOnce` |
| With `-keep`, a run found late is printed, kept and counted, with no question | `TestResumeKeep`, a new case |
| The alert is raised before the question, and counts the runs waiting | `TestResumeAlertBeforeQuestion`; alert package, a `Resumed` case |
| A run started after the clear is left alone | `TestResumeLeavesRunsAfterClear` |
| A run from the first list whose cancel failed is retried and never asked about | `TestResumeRetriesConfirmedCancel` |
| Cancelled runs that stay open, as they do with no worker, don't hold the second check until its limit and are cancelled once | `TestResumeDoesNotWaitForCancelledRuns` (uses the fake's `sticky`) |
| Listings that keep failing after the clear: the halt is cleared, the alert is raised and says so, and `resume` returns an error. A cancel that keeps failing after the question: the run is named, and `resume` returns an error | `TestResumeReportsUnfinished`, one case each; alert package, a `Resumed` case |
| An interrupt after the clear still runs the second check, raises the alert, and cancels what was found | `TestResumeInterruptedAfterClear` |
| The order of steps | `TestResumeConfirmsBeforeChangingAnything`, updated |
| Without confirmation, nothing changes | `TestResumeRefusedLeavesHaltStanding`, unchanged |
| Against a real server, a run started immediately before `resume` is cancelled, whichever list finds it | `TestHaltAgainstLiveTemporal`: answer the question with anything but `keep`, remove the wait before `resume` that PR #55 added, and wait on the run's own status instead of the listing |

The live test can pass without ever hitting the delay, so the first test, with a fake listing, is the proof.

## Out of scope

- **`halt`'s drain.** A run that starts during the halt and slips past its two empty listings is one that `resume` now finds.
- **Refusing a label during a halt.** The webhook server has no database access, by decision 0015.

## Known limits to record

- **The wait is a margin, not a guarantee.** Two quiet listings one second apart cover the delay measured here. Temporal gives no upper bound, so a listing that trails by more than that can still miss a run.
- **Two clocks are compared.** The halt's times come from Postgres and a run's start time from Temporal. They share one machine today. If they are ever split, clock skew moves both ends of the range.

## Done when

- Every run started between the halt and the clear, and listed before the second check ends, is cancelled unless the owner kept it, with `-keep` or by typing `keep`.
- Every such run is named in the terminal, and the alert counts it as cancelled, kept or waiting for a decision.
- No migration, no contract change, no workflow change and no new dependency.
- The docs above are updated, the ticket's guide page is written from `docs/guide/tickets/_template.md`, and `make check` passes.
- The PR lists each requirement ID with its test.
