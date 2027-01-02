---
description: Run the Opus reviewer against the current branch; full the first time, only what changed after that
---

Use the ticket-reviewer subagent to review the current branch against its ticket.

Pass it the ticket number: $ARGUMENTS. If that is empty, take it from the branch name.

1. Run `.claude/scripts/review-snapshot.sh last`, then `.claude/scripts/review-snapshot.sh take`, and keep both results.
2. If `last` printed nothing, this is the ticket's first review: ask for a full review. If it printed a snapshot, ask for a follow-up review: pass both snapshots and the findings that were fixed since.
3. Tell the reviewer about anything in the working tree that is not part of the ticket, so it skips it.
4. Once the reviewer has reported, run `.claude/scripts/review-snapshot.sh save <the sha from take>`. Do not save if the review failed or was cut short.

If I ask for a full review, do one whatever `last` printed.

Report its findings without acting on them. I will decide which to fix.
