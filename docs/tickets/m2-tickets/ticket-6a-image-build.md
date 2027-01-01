# Ticket 6a — Sandbox images built in CI

**Status:** ready to build, 2026-12-30, starting with "Check first". Revised the same day after two independent reviews. The owner's decisions are in the last section.

**Requirements:** FR-SEC30 (images built by CI, private, scanned weekly, updated by reviewed pull request), FR-SEC4 (sandbox isolation), FR-SEC12 (tiers), NFR-PO1 (macOS and Linux), NFR-M4 (Grype), NFR-M7, NFR-M9 · **Threat:** I11 · **Review list:** RL-5 · **Decision to amend:** 0011 · **Design:** [`m2-design.md`](m2-design.md) sections 7 and 13

## Why this comes before ticket 2

Decision 0011 requires the image build before any new image is made, and ticket 2 needs a Python image. The design doc's ticket table does not show that dependency; this ticket corrects it.

Today the only sandbox image, `java21`, was built by hand on the owner's Mac. Its digest pins what runs but not how it was made.

## Two pull requests, one session each

| Part | Contents | Depends on |
|---|---|---|
| **1** | The workflows, `java21` on two architectures, the digest record, the worker's startup checks, the docs | "Check first" |
| **2** | A minimal Python image | Part 1's "Checks after merging" have passed |

Publishing runs only on `main`, so part 1 can be proven only after it merges. Part 2 shows that a new image needs no workflow change.

## What the code check changed

Checked on 2026-12-30 against `main` at `e9971de`, the live repository settings and vendor docs. Decision 0011's outline does not work as written.

1. **`java21` is arm64 only.** CI's `ubuntu-latest` runner is x86, so a plain CI build would not run natively on the owner's Mac.
2. **The digest pull request would edit the wrong file.** `deploy/sandboxes.yaml` is a placeholder, and `TestLoadConfigShippedFile` requires it to stay one. The real pins are in `deploy/local/`, which git ignores.
3. **The worker cannot pull a private image.** `ensureImage` (`internal/sandbox/docker/provider.go`) passes no registry credentials, and the Docker API does not read `docker login`'s. It works today only because the image is already on the daemon. Read from the code, not tested live.
4. **CI cannot tell which images serve a `local_only` repository.** Tiers are in `deploy/local/repos.yaml`.
5. **A rebuild of pinned contents fixes nothing.** The weekly job has to propose newer pins instead.
6. **GitHub Actions may not open pull requests here.** The repository setting is off.
7. **A package's first visibility is unclear.** One GitHub page says a package created with `GITHUB_TOKEN` inherits the repository's visibility, which is public. Another says visibility is never inherited.
8. **The x86 runner's Docker cannot name an unpublished image by digest.** It runs Docker 28, whose default image store gives a local image no digest. The provider accepts only digests, so every image test would try to pull and fail.

## Check first

Do these before writing the workflow. If one fails and its fallback does not work, stop and report.

| Check | If it fails |
|---|---|
| On `ubuntu-24.04` and `ubuntu-24.04-arm`: with `containerd-snapshotter` on in `daemon.json` and Docker restarted, a built image can be inspected and run as `name@sha256:…`, and `docker save` keeps that digest | Push to a throwaway registry on `localhost`, itself pinned by digest, and test from there |
| Skopeo on `ubuntu-24.04` pushes that archive with `--preserve-digests` | Propose the tool needed and wait: it would be a new dependency |
| `apt-get install git` works from the Ubuntu snapshot on both architectures | Pin the exact git version for each architecture. A rebuild then fails loudly once Ubuntu drops that version. Published images are unaffected |
| The same from the Debian snapshot, for part 2 | As above |
| A job's `GITHUB_TOKEN` can read a package's visibility through the API. GitHub's docs list only other token types | Try an anonymous pull. Only an explicit denial counts as private; a network error stops the job. A separate signed-in check must show the package exists |

**Ubuntu snapshots do serve arm64**, from the ordinary path. The `ubuntu-ports` path returns 401. Write the sources out as `https://snapshot.ubuntu.com/ubuntu/<timestamp>` for noble, noble-updates and noble-security, rather than relying on `apt --snapshot`.

## Owner setup

Before part 1 merges:

1. **Settings → Actions → General:** turn on "Allow GitHub Actions to create and approve pull requests".
2. **Same page, fork pull requests:** require approval for **all** outside contributors. Today only first-time contributors need it. Step 3 lets this public repository read private packages, and GitHub warns that its forks may then be able to as well.
3. **On the `java21` package, Manage Actions access:** add `austmsk/conclave` with the Write role.

Before part 2 merges:

4. **Create the Python package by hand:** push any small image to `ghcr.io/austmsk/conclave-sandbox-python`, confirm its page says private, then repeat step 3 for it.

---

## Part 1

### Build and publish: `.github/workflows/images.yml`

It runs on pull requests and pushes to `main` that touch `deploy/images/*/**`, `deploy/images/grype.yaml` or the workflow itself, and by hand (`workflow_dispatch`, with an image name or `all`). `digests.yaml` is not in that list, so merging a digest pull request does not start another build.

| Job | When | Permissions | Does |
|---|---|---|---|
| `select` | always | `contents: read` | Lists the images to build, and which of them to publish |
| `build` | always, per image and architecture, on `ubuntu-24.04` and `ubuntu-24.04-arm` | `contents: read` | Builds, tests and scans. On `main`, saves the image as an artifact |
| `publish` | `main`, after every `build` passes | `contents: read`, `packages: write` | Checks the package is private, pushes both builds, and combines them under one index digest |
| `record` | after `publish` | `contents: write`, `pull-requests: write` | Opens or updates the digest pull request |

**Which images are built**
- **An image is published only if it changed**: its directory differs from the `source_commit` in `digests.yaml`, or it has no entry. A manual run can force one.
- The comparison is with the record, not the previous commit. So a run that failed, was cancelled, or was blocked by a scan is picked up by the next one.
- A change to `images.yml` or `grype.yaml` builds and tests every image, but still publishes only the changed ones. Otherwise adding Python would give `java21` a new digest for no reason.

**Two merges close together**
- Runs on `main` share one concurrency group and never cancel a run in progress. GitHub may drop a waiting run when a newer one arrives, which is safe because of the rule above.
- `record` uses one fixed branch, `images/digests`, rebuilt from current `main` each time, so there is at most one digest pull request.
- It keeps the entries of images it did not publish, and refuses to replace an entry with one from an older commit.

**Publishing**
- `publish` fails if a pushed digest differs from the tested one. `build` stores the tested digest beside the image, because outputs from parallel jobs overwrite each other.
- `--provenance=false`, so each build is one manifest and the index holds exactly two.
- `publish` passes the digests to `record` as a job output. `record` checks each against `^sha256:[0-9a-f]{64}$`.
- **It is not a required check.** It is path-filtered, so requiring it would block every other pull request, as `ci.yml` explains.

### Weekly: `.github/workflows/images-weekly.yml`

A separate file, so a scheduled run can never publish. It can also be started by hand.

| Job | Permissions | Does |
|---|---|---|
| `rescan` | `contents: read`, `packages: read` | Scans every digest under `platforms` in `digests.yaml`. Scanning the index would cover only the runner's own architecture |
| `find-pins` | `contents: read` | Finds the newest base digests and the package versions a newer snapshot would install, on each architecture |
| `refresh` | `contents: write`, `pull-requests: write` | Opens or updates one pull request, on the fixed branch `images/refresh` |

- **`refresh` opens nothing unless a base digest or an installed package version changed.** The snapshot date alone is not a reason. When something did change, the base digest and date move together, because an older snapshot can conflict with a newer base.
- With the exact-version fallback, `find-pins` looks up each architecture's git version and `refresh` updates those instead.
- Merging the refresh pull request goes through the normal build.
- **Updated by hand:** Grype, action pins and Python packages. `GITHUB_TOKEN` cannot change workflow files.
- A failed `rescan` notifies the owner through GitHub. Its log says whether it found a vulnerability or could not scan.
- GitHub disables schedules in a public repository after 60 days without activity. The runbook says how to turn it back on.

Pull requests opened by `GITHUB_TOKEN` wait for the owner to click "Approve workflows to run". That is accepted: the alternative is storing another credential.

### Security rules

| Rule | Checked by |
|---|---|
| No `pull_request_target` or `workflow_run` | `TestWorkflowPolicy` |
| Every action is pinned to a full commit SHA, including the three in `ci.yml`, which use tags today | `TestWorkflowPolicy` |
| Each workflow's default is `contents: read`. Only `publish`, `record` and `refresh` have a write permission, and each has an exact `if` naming `refs/heads/main` and its allowed events | `TestWorkflowPolicy` |
| No Actions secret is used, only `GITHUB_TOKEN`, and no checkout leaves it on disk | `TestWorkflowPolicy` |
| No `${{` inside a `run:` block. Values go through `env:`, because image names come from directory names | `TestWorkflowPolicy` |
| `record` and `refresh` run only checkout, `git` and `gh`: no downloaded tool, artifact, cache or repository script | `TestWorkflowPolicy` for actions; review for the rest |
| `publish` runs nothing from a Dockerfile, and stops if the package is missing or not private, before pushing and again after | A step in the job; review |
| No privileged container and no Docker socket mounted into one, including a `docker-container` builder, which is privileged | Review |
| No private repository name, tier or local configuration in a workflow, log or `digests.yaml` | Review |

**What these rules do not cover**

- **Nothing private may ever go in an image under `deploy/images`.** The Dockerfiles are public, and the build artifacts can be downloaded from a public repository. They are saved only on `main` and kept for one day. The private package is an extra layer, not a place for secrets.
- **Someone with write access can still publish,** by editing a workflow on their own branch. A fork cannot. Conclave's agents cannot either, because the GitHub App has no `workflows` permission.
- **A `contents: write` token could merge a pull request that is already green**, because `main` needs only `check` and no approval. That is why `record` and `refresh` run so little.

### Pinned contents

- `java21` keeps its base image digest, which already covers both architectures. git comes from the dated snapshot, or the fallback above.
- The same package versions are required on a rebuild. Identical bytes are not.

### Testing an image

`make test-image` runs these, locally or in CI, with `-count=1`. It fails if any named test did not run.

| Variable | Meaning |
|---|---|
| `CONCLAVE_SANDBOX_IMAGE` | The image under test, by digest. Replaces `CONCLAVE_SANDBOX_JAVA21_IMAGE` |
| `CONCLAVE_SANDBOX_IMAGE_NAME` | Its directory under `deploy/images`. It picks the toolchain test, and an unknown name fails |
| `CONCLAVE_SANDBOX_IMAGE_REQUIRED` | An unset image is a failure, as `CONCLAVE_GITLEAKS_REQUIRED` does for gitleaks. `ci.yml` does not set it |
| `CONCLAVE_REQUIRE_INTEGRATION` | Already exists: missing Docker is a failure |
| `CONCLAVE_SANDBOX_TEST_IMAGE` | Already exists: set to the same image for the `internal/agent` tests only |

- **The agent's own tools are tested too.** They have only ever run against BusyBox, and `java21` has GNU `find` and `grep`. If a test merely assumes BusyBox, fix the test. If a tool really misbehaves, stop and report it.
- `internal/sandbox/docker`'s tests are left out: they need `nc` and `/bin/busybox`.

### Scanning

- **Grype**, downloaded as a release tarball and checked against a SHA-256 in the workflow, as gitleaks is. No third-party action.
- **A fixable critical vulnerability blocks publishing:** `--only-fixed --fail-on critical`. A second, non-blocking report puts everything found in the job summary.
- An accepted finding goes in `deploy/images/grype.yaml` with a reason, passed with `-c`: Grype does not look there by itself. Merging it starts a new run, which publishes what was blocked.
- Exit code 2 means "vulnerability found". Any other failure means "scan failed" and also blocks. An out-of-date database counts as a failure (`GRYPE_DB_REQUIRE_UPDATE_CHECK=true`).

### The digest record: `deploy/images/digests.yaml`

```yaml
images:
  java21:
    image: ghcr.io/austmsk/conclave-sandbox-java21@sha256:<index digest>
    platforms:
      linux/amd64: sha256:<manifest digest>
      linux/arm64: sha256:<manifest digest>
    source_commit: <40 hex>
    run_id: <Actions run that built it>
```

- It starts empty. The first publish fills in `java21`.
- **Nothing in the worker reads it.** The owner copies `image` into `deploy/local/sandboxes.yaml`, so no image reaches a worker without that step.
- The weekly scan covers the recorded image, not an older one the owner still runs. The runbook sets a limit for adopting a new digest: one week, or one day if it fixes a critical vulnerability.
- **Never delete a published digest that a dataset or recorded run names.** That includes the old `java21` (`sha256:8fcd9711…`), which the Milestone 1 trials ran on.

### Worker startup checks

`internal/contracts` does not change. The logic goes in `internal/sandbox` and the Docker provider, not `package main`, so ticket 3's benchmark worker can call it for per-task images.

1. **A `local_only` repository's image must start with `localhost/` or `localhost:<port>/`.** Anything else is refused, naming the repository. Docker reads a name with no host as Docker Hub, so those are refused too. This needs only configuration, so it runs beside `checkAlerts`, before any database write.
2. **Every configured image is on the daemon and built for its architecture.**
   - One error lists every problem image once. The advice is `docker pull` for a registry image, and rebuild or load for a `localhost` one.
   - It runs after the startup sweep. **That does not guarantee cleanup:** the sweep skips sandboxes younger than two hours, and the scheduled reaper needs a running worker. The runbook says to restore the image, or run `conclave halt`, which sweeps every sandbox.

Decision 0011 asked for "present or pullable". This checks presence only, because pulling would mean giving the worker a registry credential.

**Building a `local_only` image:** put it in `deploy/local/images/<name>`, which git ignores, and build it as `localhost/conclave-sandbox-<name>`. `docs/running-locally.md` gives the commands for that and for finding its digest.

### Docs

| File | Change |
|---|---|
| Decision 0011 | A dated amendment: both architectures, the digest record, presence only, the `local_only` rule, Grype and why (NFR-M4), and the weekly scan and refresh in place of a weekly rebuild |
| `scope-and-requirements.md` (FR-SEC30), `security-and-threat-model.md` (I11) | "Rebuilt and scanned weekly" becomes "scanned weekly, with newer pinned contents proposed as a reviewed pull request". Approved by the owner, 2026-12-30 |
| `m2-design.md` | Section 13: ticket 2 also depends on 6a. Section 5.3: the run snapshot records the CPU architecture, which ticket 3 builds. Ticket 1a edits section 13 too, so expect a small conflict |
| `running-locally.md` | The worker does not pull private images; the two new startup refusals, in the startup steps and "If it fails"; `local_only` images |
| `runbooks.md` | "Sandbox image lost", adopting a digest and its time limit, accepting a finding, re-enabling the schedule |
| `m1-exit-checklist.md` (FR-SEC30), decision 0016 (the same row) | A dated note that the build exists |
| Comments in the `java21` Dockerfile, `deploy/sandboxes.yaml` and `gate_docker_test.go` | They say packages are not pinned, or that the image is built locally |
| The guide page | From `_template.md` |

### Tests for part 1

New names are proposals.

| Requirement | Behaviour | Test |
|---|---|---|
| FR-SEC30 | The workflow rules above | deployfile `TestWorkflowPolicy` |
| FR-SEC30 | `digests.yaml` parses; every image is pinned by digest with both platforms and has a directory | sandbox `TestImageDigestsFile` |
| FR-SEC30, NFR-PO1 | Missing and wrong-architecture images stop the worker, all named in one error, each once, with the right advice | sandbox `TestCheckImagesNamesEveryProblem` |
| FR-SEC30, NFR-PO1 | The provider tells apart a present, an absent and a wrong-architecture image | docker `TestHasImage` |
| FR-SEC12, FR-SEC30 | **Attack:** a `local_only` repository naming a registry image, a Docker Hub name, or a name with no host is refused | sandbox `TestLocalOnlyRequiresLocalImage` |
| FR-SEC4 | The image runs as uid 1000, declares no volume and has no setuid or setgid file | gate `TestSandboxImageHardened` |
| FR-SEC4 | Its toolchain runs with no network: for `java21`, compile and run a class | gate `TestSandboxImageToolchain` |
| FR-SEC4 | Staging, diff, reports and rebase work in it | gate `TestStage_DockerRoundTrip`, `TestRunCommands_DockerReport`, `TestRebase_DockerApplies` (existing) |
| FR-SEC4 | The agent's search, file and patch tools work in it and cannot leave the workspace | agent `TestAttackToolsRefuseSymlinks`, `TestSearchDoesNotFollowSymlinkOut`, `TestFileToolsInDocker`, `TestApplyPatchAppliesDocker` (existing) |

---

## Part 2: the Python image

- `deploy/images/python/Dockerfile`: `python:3.13-slim-trixie` pinned by index digest, git from a dated Debian snapshot, and pytest from a requirements file installed with `--require-hashes`.
- Debian snapshots need `check-valid-until=no`, or builds start failing once the snapshot is about two weeks old.
- It meets the needs listed in the `java21` Dockerfile, and passes the same tests.
- Nothing specific to a task. Ticket 2 or 6b adds what its tasks need.
- `TestSandboxImageToolchain` gains a Python case: run pytest, then read its JUnit report with the gate's parser.
- If this part needs a change to either workflow, say so in the pull request: the pipeline was meant not to need one.

---

## Checks after merging

These cannot run in a pull request. Part 2 repeats 1 to 3 for Python.

1. Both builds pass, and the published index lists exactly `linux/amd64` and `linux/arm64`.
2. The package is still private.
3. The digest pull request opens, its checks run once approved, and merging it starts no build.
4. The owner pulls the new digest, puts it in `deploy/local/sandboxes.yaml`, and the worker starts. With a digest that is not on the machine, it refuses and names the image.
5. The weekly workflow, started by hand, scans both architectures, and either opens a refresh pull request or reports that nothing changed.
6. After part 2: `java21`'s digest did not change.

## Out of scope

- Giving the worker registry credentials.
- Signed build attestations. Nothing would verify them yet.
- JS/TS and Java benchmark images (6c, 6d), and SWE-bench's own images. **Ticket 7 should check early whether those run on arm64.**
- Per-task images in `sandboxes.yaml` (ticket 2 onward).

## Done when

- Both parts are merged with `make check` passing, and `digests.yaml` records both images.
- The checks after merging have passed, with results in the guide page.
- The pull requests name the test for each requirement and say how RL-5 holds.
- The only new tool is Grype, and `go.mod` is unchanged.

## Owner decisions, 2026-12-30

1. **Both architectures, from the start.** Benchmark tasks pin image digests, so adding x86 later would force a new dataset version. A failure on either one blocks publishing.
2. **Grype is the scanner.** Trivy's releases and its GitHub Action were compromised in March 2026.
3. **A minimal Python image is included,** to prove the pipeline and unblock ticket 2.
4. **GitHub's hosted runners are acceptable** under the security rules above. No private code, model key or App key is ever on one.
5. **Two pull requests,** one session each.
6. **Only fixable critical findings block publishing.** Everything else is reported.
7. **The worker checks that images are present and never pulls private ones,** so it needs no registry credential.
8. **FR-SEC30 and threat I11 are reworded:** a weekly scan and refresh, not a weekly rebuild. Part 1 makes the change.
9. **Workflow runs from every outside contributor need approval,** not only from first-time ones.
10. **The Python image uses Python 3.13.**
