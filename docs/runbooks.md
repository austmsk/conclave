# Runbooks

What to do when Conclave raises an alert, and how to use the kill switch. Each alert issue in the operations repository links to its section here ([`internal/alert`](../internal/alert), FR-SEC31, decision [0015](decisions/0015-kill-switch-alerts-and-reaper.md)). For a suspected compromise, follow the [incident response runbook](security-and-threat-model.md#incident-response-runbook), whose first step is the halt below.

Every `conclave` command runs on the central machine. Each one reads `CONCLAVE_OPERATOR_DATABASE_URL`, a login in `conclave_operator`, from the secrets file outside the repository, once, and unsets it. `halt` warns and tries anyway if the login is wrong, since a kill switch must not wait on configuration; the database still refuses a halt from a login that cannot record one. Every other command refuses a wrong login. Each halt and resume prints the database login that recorded it. Beyond that:

- **`halt` needs only Postgres to record the halt.** Everything else it connects to after the halt is recorded, each connection bounded to 15 seconds. A system it cannot reach is reported as a warning, its steps are skipped, and the halt goes on; the halt then ends "incomplete". That covers Temporal (nothing is cancelled), Docker (nothing is swept), and GitHub: a missing or broken `-github-config`, alerts block or `CONCLAVE_GITHUB_APP_KEY_FILE` means the alerts go to the local log only. Give it `-alert-log <path>`, the same log the worker writes, and normally `-github-config deploy/local/github.yaml` and the key file as well.
- **`alert-test`** needs `CONCLAVE_GITHUB_APP_KEY_FILE`, `-alert-log`, and `-github-config deploy/local/github.yaml` with its `alerts:` block filled in.
- **`resume`** needs Temporal, to list and cancel the runs started during the halt. If Temporal is unreachable, it refuses and the halt stands.
- **All commands:** `-temporal-address` and `-temporal-namespace`, if not the defaults.

## Halt

**When:** you suspect a compromise, an agent is doing something you didn't ask for, or spend is running away faster than the caps catch. A halt is safe to run as a drill.

```
conclave halt -reason "why, in a few words" -github-config deploy/local/github.yaml -alert-log <path>
```

`conclave halt` does the following, in order. Every step is safe to repeat, so running `halt` a second time continues the first halt rather than starting another.

1. **Records the halt** as a `set` row in `halt_events`. This happens before anything else, in Postgres rather than in Temporal or on GitHub, so it holds even when either of those is the problem. A second `halt` while halted keeps the first row and its time.
2. **Raises the halt alert.** It is written to the local alert log first, then opened as an issue in the operations repository. If delivery fails, the failure is recorded in the log and the halt goes on.
3. **Pauses the `conclave-reaper` schedule.**
4. **Cancels every open workflow.** Only root workflows are cancelled: a feature workflow cancels its own task child and releases its sandbox from a disconnected context. The CLI lists open workflows again and cancels any new ones until two listings in a row, a second apart, find none open, or `-drain` (3 minutes by default) runs out. That catches a label applied during the halt, even though Temporal's listing trails a new start by a moment.
5. **Sweeps every sandbox with no age cutoff.** Each recorded, unreleased sandbox is released, and every unrecorded sandbox container in the worker's namespace is removed. A sandbox still in use is removed too: that is the point of a halt.
6. **Checks what is left:** attempts with a sandbox and no `sandbox_released_at`, and containers carrying the `conclave.sandbox` label. It prints both counts.
7. **Comments on the halt's issue** with what it did: workflows cancelled and still open, sandboxes released and reaped, and what remains.

Each worker polls `halt_events` every 5 seconds. When it sees the halt it keeps running for `-halt-grace` (3 minutes by default), which must be longer than the attempt heartbeat timeout of 2 minutes, so the cancellations it receives can finish their cleanup. A worker given a shorter grace refuses to start. Then it exits with "halted by the kill switch". A worker refuses to start while the halt stands.

**Check afterwards:**

- The halt comment says nothing is still open and nothing remains. If something does, run `conclave halt` again. Then check by hand:
  - `docker ps -a --filter label=conclave.sandbox`
  - `SELECT id, sandbox_id FROM attempts WHERE sandbox_id IS NOT NULL AND sandbox_released_at IS NULL;`
- Every worker process has exited.
- The Temporal UI shows no running workflow. A workflow still open is waiting on a cleanup activity no worker is left to run; it finishes after resume.

**Resume** when it is safe to start work again:

```
conclave resume -reason "why" -alert-log <path> [-keep] -github-config deploy/local/github.yaml
```

Run it yourself at a terminal. It lists the runs it would cancel, then asks you to type the halt's ID, and it refuses when stdin is not a terminal, so a script or a coding agent cannot lift a halt. There is no flag to skip this.

`resume` lists every workflow started after the halt's time. These are labels applied during the halt, which the webhook server, having no database access, could not refuse. It cancels them unless you pass `-keep`, so nothing you didn't see starts on its own. It then records a `clear` row, unpauses the reaper schedule, and comments "Kill switch: halt lifted" on the halt's alert issue. **If you see that comment and did not run `resume`, halt again at once and treat it as an incident.** Start the workers again afterwards. To run an issue that was cancelled this way, remove the trigger label and apply it again.

## Budget cap

**When:** an alert titled "Budget cap: a feature request is paused". A model call was refused because the attempt, feature request or monthly cap (FR-SEC9) would have been passed. The feature request is in `needs_attention` with reason `budget_cap:<kind>`. Its attempts and their recorded spend are kept.

1. Read the alert's **Where** line. It gives the repository, issue, feature request and workflow. The issue's status comment shows the same stop.
2. Decide whether the spend is expected. The query below lists the feature request's cost events:
   ```
   SELECT role, model, input_tokens, output_tokens, cost_usd, occurred_at
   FROM cost_events WHERE feature_request_id = '<id>' ORDER BY occurred_at;
   ```
3. If the spend is expected, raise the cap the alert names in `deploy/local/router.yaml` (`budgets:`), restart the worker, and comment `/continue` on the issue. `/continue` checks the caps first. If the run is still over a cap, the reply names the cap and nothing changes.
4. If not, comment `/cancel`.

A second stop of the same feature request, after a `/continue`, comments on the same open issue. Close the issue once it is dealt with; a later stop then opens a new one.

## Alert delivery failed

**When:** a `conclave` command printed a delivery error, the worker logged "raising the budget cap alert", or an alert you expected never arrived. The alert is still in the local log, which is written before delivery is tried.

1. Read the local log. It holds one JSON object per line:
   - an `alert` entry, with the whole alert;
   - then a `delivery` entry, with `outcome` `delivered` (and the issue number) or `failed` (and the error).

   A retried delivery may write the same occurrence twice, so group entries by occurrence:
   ```
   jq -c 'select(.type == "delivery" and .outcome == "failed")' <path>
   ```
2. Check the GitHub side:
   - The operations repository is in the App's installation.
   - `alerts.repository_id` in `github.yaml` is its numeric ID.
   - The installation grants `issues: write`. A token for the operations repository asks for issues and metadata only, and any wider token is discarded unused.
   - Watch for `HTTP 401`: a rejected key or a revoked installation.
3. Act on the alert from the log itself if GitHub is down or suspect. A halt does not depend on delivery.
4. Retrying the same occurrence is safe: it finds its issue or comment and posts nothing twice. For a budget cap, the worker retries for up to 10 minutes and then gives up, and the issue's status comment still shows the stop. For a halt, `conclave halt` again redelivers it.

**Make the log append-only for its owner too.** By default the file is opened only for appending, with mode 0600, and never through a symlink, but its owner could still truncate it.

- macOS: `chflags uappnd <path>`
- Linux: `sudo chattr +a <path>`

To rotate or move the log, clear the flag first (`chflags nouappnd`, or `chattr -a`), then copy the file aside and start a new one.

## Alert test

**When:** after setting up the operations repository, or to check that alerts still arrive.

```
conclave alert-test -github-config deploy/local/github.yaml -alert-log <path>
```

This raises a `digest` alert titled "Alert test". The local log gains an `alert` entry and a `delivery` entry, and an issue opens in the operations repository, labelled `conclave-alert` and `severity:digest` and assigned to you. Running it again while that issue is open adds a comment rather than a second issue, which shows deduplication works. Close the issue when you are done.

## Sandbox image lost

**When:** every attempt errors at sandbox creation with `pulling image: …`. Or, before that happens, `docker image inspect <image@sha256:…>` from `deploy/local/sandboxes.yaml` reports no such image. The daemon no longer holds the pinned image, and could not pull it.

Each pinned image has two copies off the daemon (decision 0011, amendment of 2026-11-21): the private GHCR package `sandboxes.yaml` names, and a `docker save` archive you keep outside the repository.

**From GHCR, the normal path:**

1. Log Docker in with a token that has `read:packages`, for example `gh auth token | docker login ghcr.io -u <your user> --password-stdin`. A `pulling image: … denied` or `unauthorized` error means this step is missing or the token has lost the scope.
2. Pull by digest: `docker pull <image@sha256:…>`, exactly as `sandboxes.yaml` names it.

**From the archive, when GitHub is unreachable:**

1. Check the archive is the one you saved: `shasum -a 256 -c <archive>.sha256`.
2. Load it: `docker load -i <archive>.tar`.

**Then, either way:**

1. Confirm the daemon holds the pinned digest again: `docker image inspect <image@sha256:…>` prints the image, and its `Id` is the digest in `sandboxes.yaml`.
2. Start the worker. Run `/continue` on any feature request that stopped in `needs_attention` while the image was missing.

If you have no archive, rebuild from `deploy/images/<name>/Dockerfile`. The rebuild will very likely have a new digest, because the Dockerfile's packages are not pinned. Put the new digest in `deploy/local/sandboxes.yaml`, and treat it as a new image: every later run uses it.

**Keeping both copies current:** until CI builds the images, whenever you rebuild one and change its digest, push it and save it again:

```
docker push <image>:<tag>            # prints the digest to pin
docker save <image>:<tag> -o <archive>.tar
shasum -a 256 <archive>.tar > <archive>.tar.sha256
```

## Deploy a new version

The webhook server and the worker are separate programs, and both must run the new version. Start the server before the worker:

1. Stop the worker, then the server.
2. Start the new server, and check that it is running.
3. Start the new worker.

The server reads the owner's commands, and the worker writes the comments that name them. A new worker beside an old server can tell you to type a command the old server doesn't know, such as `/continue`. That server ignores it, with no reply and no audit row. If it happens, start the new server and comment again.
