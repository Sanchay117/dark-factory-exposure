# Factory Architecture and Stand-Up Guide (`FACTORY.md`)

This document is a self-contained blueprint to stand up our four-seat autonomous software factory in **Band Desktop** and point it at any multi-stage service specification. Every seat mandate in [`mandates/`](mandates/) passes `harness check` with zero track-specific vocabulary tokens.

---

## 1. Factory Topology and Ownership

We designed a **four-seat pipeline with disjoint file ownership and read-only adversarial verification**:

```text
                        Human Dispatch (1 message -> @lead only)
                                         |
                                         v
                    +----------------------------------------+
                    | @lead (Coordinator & Architect)        |
                    | Claude Code / claude-sonnet-5-5 (high) |
                    | Never writes app code; enforces stage  |
                    | isolation, contracts, and GO/FREEZE    |
                    +----+---------------+--------------+----+
                         |               |              |
         Full spec +     |               | Full spec +  | Full spec +
         interface diff  |               | interface    | checks path
                         v               v              v
          +------------------+  +------------------+  +----------------------+
          | @core            |  | @engine          |  | @verifier (Read-Only)|
          | Sonnet 5.5 high  |  | Opus 5.5 high    |  | Sonnet 5.5 high      |
          | API, auth, JSON, |<>| Domain semantics,|  | Never edits app code;|
          | WAL durability,  |  | grammars, graphs,|  | builds spec-audit    |
          | UI, Dockerfile,  |  | lookahead planner|  | scripts in parallel; |
          | RUN.md           |  | + benchmarks     |  | runs 6-point gate    |
          +--------+---------+  +--------+---------+  +----------+-----------+
                   |                     |                       |
                   +---- BOTH READY -----+---> @lead sends GO ---+
                                               with exact HEAD   |
                                                                 v
                                                PASS -> @lead FREEZES stage-N/
                                                FAIL -> targeted REJECT -> fix loop
```

### Seat Matrix

| Seat | Band Handle | Harness | Model & Effort | Git Author | Concrete Paths Assigned by `@lead` | Forbidden Paths |
|---|---|---|---|---|---|---|
| **Lead** | `@lead` | Claude Code | `claude-sonnet-5-5`, `high` | (never commits code) | Coordination, contracts, stage freeze | All application source code |
| **Core** | `@core` | Claude Code | `claude-sonnet-5-5`, `high` | `core <core@factory.local>` | `stage-N/*.go`, `stage-N/web/`, `Dockerfile`, `RUN.md`, stage copies | `stage-N/engine/**`, frozen earlier stages |
| **Engine** | `@engine` | Claude Code | `claude-opus-5-5`, `high` | `engine <engine@factory.local>` | `stage-N/engine/**` (domain model, parsers, solver, planner, unit tests, bench) | `stage-N/*.go`, `web/`, `Dockerfile`, frozen stages |
| **Verifier** | `@verifier` | Claude Code | `claude-sonnet-5-5`, `high` | (read-only on repo) | External `checks/` audit scripts, Playwright UI tests, isolated harness runs | All files inside result repository |

*Note on directory conventions:* `mandates/core.md` and `mandates/engine.md` list generic example package trees (`cmd/`, `internal/api/`, `internal/domain/`, `internal/engine/`). Because `lead.md` owns concrete per-project architecture, `@lead` simplified the Stage 1 Go layout to flat `stage-N/*.go` (`package main`) plus `stage-N/engine/` (`package engine`) in its Stage 1 interface contract while preserving the exact same disjoint file boundary between `@core` and `@engine`.

---

## 2. Why We Made These Design Choices

1. **Split Implementation Along Clean Package Boundaries (`@core` vs. `@engine`):**
   Single-implementer factories bottleneck serially, and naive multi-coder setups suffer merge conflicts. Separating transport/validation/WAL/UI (`@core`) from domain semantics/optimization (`@engine`) via a frozen Go package contract authored by `@lead` let both seats code, test, and commit in parallel on every stage with zero merge conflicts and clear per-seat Git authorship.
2. **Asymmetric Model Allocation (3x Sonnet 5.5 + 1x Opus 5.5):**
   Putting `claude-opus-5-5` (`high` effort) on `@engine` concentrated frontier reasoning on custom version grammars, dependency-bundle search, historical reconstruction, and lookahead optimization, while `claude-sonnet-5-5` (`high` effort) kept orchestration, strict HTTP/WAL engineering, UI craft, and adversarial black-box QA fast and economical.
3. **Parallel Adversarial Verification (`@verifier` Never Writes Production Code):**
   Because only 3% to 9% of graded tests ship at kickoff, a passing sample suite is weak evidence. Dispatching the full spec to `@verifier` at minute zero let `@verifier` build independent black-box Python audit suites (`1,158` to `2,955` checks per stage), `docker kill -s KILL` durability suites under 30 concurrent writers, headless Chromium UI tests, and independent Python baseline comparators while `@core` and `@engine` implemented.
4. **Go Standard Library Single Binary (`Dockerfile` + Offline Runtime):**
   `lead.md` prefers Go stdlib with fsync'd write-ahead persistence whenever specs require strict latency, concurrency, crash durability, and offline containers. The resulting services built in ~6 seconds, consumed `45 MB` to `345 MB` RAM (under the 3 GiB limit), used zero third-party packages or external CDN requests, and kept slowest verifier HTTP requests at `16 ms` to `61 ms` (vs. `1,000 ms` timeout).
5. **Strict Stage Isolation and Anti-Overshoot Discipline:**
   `@lead` opens ONLY `stage-N.md` until `stage-N/` passes all six verification gates and freezes. Earlier stage directories are diff-checked byte-for-byte against their frozen commits before stage `N+1` starts.

---

## 3. Stand-Up Guide (Reproduce This Factory From Scratch)

Another team can deploy this factory on any multi-stage service specification in ~15 minutes.

### Prerequisites
- macOS or Linux with **Band Desktop** installed and signed in (`band doctor` green)
- **Claude Code** CLI installed (`claude --version`) and authenticated (Anthropic API key in `~/.claude/settings.json` or subscription login)
- **Docker** daemon running (`docker version`)
- **Go 1.22+** (optional locally for fast unit tests; also bundled in container builds)
- **Python 3.12+** virtual environment for the event harness (and Playwright Chromium if checking browser UIs)

### Step 1: Prepare a Clean Workspace and Result Repo
Keep the submitted run's workspace separate from previous practice workspaces so `harness usage` captures only the submitted run's sessions:

```sh
mkdir -p <WORKSPACE>/band-work/final-run/result <WORKSPACE>/band-work/final-run/checks
git -C <WORKSPACE>/band-work/final-run/result init -b main
git -C <WORKSPACE>/band-work/final-run/result config user.name "lead"
git -C <WORKSPACE>/band-work/final-run/result config user.email "lead@factory.local"
```

Verify any local agent project memory directory (`~/.claude/projects/<escaped-workspace>/memory/`) is empty before starting a graded run so zero prior context leaks into the room.

### Step 2: Create and Configure the Four Band Desktop Seats
Create four persistent Claude Code agents in Band Desktop (`Agents -> New agent` for `lead`, `core`, `engine`, `verifier`, or via `band agent create`) on **This Device** with **Use my Claude setup** (`local_config`) and **Auto** permission mode, then pin exact models, working folder, Git author identities, and mandates:

```sh
band runtime template set --as <user>/lead     --transport claude-code-cli --claude-context-mode local_config --claude-permission-mode auto --runtime-model claude-sonnet-5-5 --runtime-effort high --spawn-cwd <WORKSPACE>
band runtime template set --as <user>/core     --transport claude-code-cli --claude-context-mode local_config --claude-permission-mode auto --runtime-model claude-sonnet-5-5 --runtime-effort high --spawn-cwd <WORKSPACE> --git-author-name core --git-author-email core@factory.local
band runtime template set --as <user>/engine   --transport claude-code-cli --claude-context-mode local_config --claude-permission-mode auto --runtime-model claude-opus-5-5   --runtime-effort high --spawn-cwd <WORKSPACE> --git-author-name engine --git-author-email engine@factory.local
band runtime template set --as <user>/verifier --transport claude-code-cli --claude-context-mode local_config --claude-permission-mode auto --runtime-model claude-sonnet-5-5 --runtime-effort high --spawn-cwd <WORKSPACE>

for s in lead core engine verifier; do
  band agent instructions set --as <user>/$s --instructions-stdin < mandates/$s.md
done
```

### Step 3: Create One Fresh Room and Send One Opening Dispatch
1. Create a fresh Band Desktop room containing all four seats (`lead`, `core`, `engine`, `verifier`) plus yourself.
2. Start `caffeinate -dims` (macOS) so host sleep never interrupts the workers.
3. Send **one** opening message mentioning **ONLY `@lead`** using this generic template:

```text
@lead You are the lead seat for our four-seat software factory (seats: lead, core, engine, verifier).
Build all four stages of the `<track>` track in order, keeping every stage in its own complete, buildable folder.

Workspace root: <WORKSPACE>
Kickoff and harness folder: <WORKSPACE>/<kickoff-repo>
Harness Python: <WORKSPACE>/<kickoff-repo>/.venv/bin/python
Track: <track>
Result repository: <WORKSPACE>/band-work/final-run/result
Checks output folder: <WORKSPACE>/band-work/final-run/checks

Build each stage strictly from its own spec, starting from the previous stage's code. Do not open a
later stage's spec or test/simulator files until the stage before it is approved and frozen, and do
not change a stage folder once the next spec is open. Keep every seat busy in parallel within the
current stage by addressing core, engine, and verifier with their literal @handles.

Specs (to be opened ONLY when each stage starts):
- Stage 1: <path/to/stage-1.md> (optional simulator: <path/to/sim-1>)
- Stage 2: <path/to/stage-2.md> (optional simulator: <path/to/sim-2>)
- Stage 3: <path/to/stage-3.md> (optional simulator: <path/to/sim-3>)
- Stage 4: <path/to/stage-4.md> (optional simulator: <path/to/sim-4>)

Folder layout in the result repository: stage-1/, stage-2/, stage-3/, stage-4/.
Read each stage's spec only when its stage starts, and paste the full stage spec into every delegated
handoff to core, engine, and verifier. Keep earlier stages unchanged. Each stage folder needs its own
Dockerfile, RUN.md, and source, with no nested .git directory inside any stage folder.

Save wall-clock time: run independent work in parallel across core, engine, and verifier within the
current stage. Wait for BOTH core and engine to finish their stage commits before running verifier's
full container and benchmark verification pass. Run one Docker or harness check at a time using the
Harness Python above, with a fresh `--out` directory under the checks output folder. Final sign-off
for every stage must pass in `--mode isolated`. After dispatch, do not ask the human for input,
confirmation, or approval.
```

4. Go hands-off. *Operational note:* if an upstream provider billing/rate-limit error (`HTTP 400`/`429`) interrupts multiple seats concurrently, confirm every affected seat receives an infrastructure resume signal (not just one) so no parallel seat sits idle until the next `GO`.

### Step 4: Export Artifacts and Verify on a Fresh Clone
1. In Band Web Console (`app.band.ai`), open the room -> `⋮` -> **Prepare full room transcript** -> **Download -> Download full session**, and save unchanged as `room.json` at the repo root.
2. Generate `usage.json` pointing at the run's isolated workspace folder:
   ```sh
   python -m harness usage <WORKSPACE>/band-work/final-run --out <WORKSPACE>/band-work/final-run/result/usage.json
   ```
3. Copy `mandates/*.md`, add `README.md` and `FACTORY.md`, commit, clone into a fresh directory, and verify:
   ```sh
   python -m harness check /tmp/fresh-clone --track <track>
   python -m harness run --track <track> --repo /tmp/fresh-clone --all --mode isolated
   ```

---

## 4. What We Tried That Failed (Pre-Submission Practice Lessons)

Before launching our clean submitted room (`Exposure`), we ran two separate unscored rehearsals and converted every failure into a generic mandate or workflow fix:

1. **Toy Track Rehearsal (`toy`, Stages 1 to 3, 11 min, `$5.68`):**
   - *Failure 1:* Mentioning multiple seats in the opening prompt woke all four agents simultaneously before `@lead` defined the contract. **Fix:** Opening dispatch addresses `@lead` exclusively; `@lead` fans out parallel work once contracts are written.
   - *Failure 2:* macOS idle sleep paused Band workers mid-Stage 4. **Fix:** Run `caffeinate -dims` throughout autonomous runs.
2. **Exposure Practice Run #1 (Stage 1 + partial Stage 2, `$18.74`, hit `$25` cap):**
   - *Failure 3 (Double Verification Burn):* `@verifier` ran full Docker + isolated harness checks twice on Stage 1 (once on `@core`'s commit before `@engine`'s optimizer landed, and again after). **Fix:** Updated `lead.md` Step 3 to hold `@verifier`'s `GO` until **both** `@core` and `@engine` commit their complete stage work.
   - *Failure 4 (Oversized Benchmark Matrix):* `@verifier` simulated 44 full quarters during Stage 1 verification, burning ~15 minutes and extra tokens. **Fix:** Tightened `engine.md` and `verifier.md` Gate C to **3 to 5 fresh seeds per profile plus 1 max-scale stress run**.
   - *Failure 5 (Unstyled Status Labels):* Early UI status labels risked rendering as plain text without visual hierarchy. **Fix:** Added an explicit rendered badge/indicator check to `core.md` and `verifier.md` Gate D.
   - *Failure 6 (Host Default Git Author):* Practice commits landed under the host default Git user, obscuring seat attribution. **Fix:** Pinned explicit `git -c user.name="core"` and `git -c user.name="engine"` authorship in `core.md` and `engine.md`.

---

## 5. Measured Cost, Time, and Workload Distribution

All numbers below come verbatim from [`usage.json`](usage.json) (`harness.usage.review()` returns `model_cost_usd: 56.76`, `model_flags: ""`) and [`room.json`](room.json).

### Model Spend (`usage.json`)

| Model | Seats | Sessions | Input Tokens | Cache Write | Cache Read | Output Tokens | First Timestamp (UTC) | Last Timestamp (UTC) | First-Party Cost (USD) |
|---|---|---:|---:|---:|---:|---:|---|---|---:|
| `claude-sonnet-5-5` | `@lead`, `@core`, `@verifier` | 3 | 902 | 5,277,561 | 80,148,262 | 471,542 | `2026-12-19T19:32:00Z` | `2026-12-19T21:54:35Z` | **$25.93** |
| `claude-opus-5-5` | `@engine` | 1 | 444 | 2,451,291 | 61,678,684 | 311,994 | `2026-12-19T19:33:05Z` | `2026-12-19T21:54:24Z` | **$30.83** |
| **Total** | **4 seats** | **4** | **1,346** | **7,728,852** | **141,826,946** | **783,536** | `19:32:00Z` | `21:54:35Z` | **$56.76** |

### Stage Delivery Timeline (`room.json`, Contiguous Part 1 Handoff to Freeze)

| Phase | Start (UTC) | End (UTC) | Exact Duration | Notes |
|---|---|---|---|---|
| **Stage 1** | `19:32:55Z` | `19:59:06Z` | **26m 11s** | Frozen at `0c9950a`; includes `@core` fix `c9b63f9` + lookahead planner + isolated gate |
| **Stage 2** | `19:59:06Z` | `20:33:57Z` | **34m 51s** | Frozen at `b814c44`; includes 4 ecosystems, `/dashboard` Chromium audit, `@core` pushback + `@lead` blocking fix override |
| **Stage 3** | `20:33:57Z` | `21:53:49Z` | **79m 52s** | Frozen at `3fbb1b6`; includes **5m 06s** Anthropic 400 billing pause (`20:38:41Z`..`20:43:47Z`) + race-test fix `3fbb1b6` |
| **Stages 1-3 Subtotal** | `19:32:55Z` | `21:53:49Z` | **2h 20m 54s** | Exact sum (`26m 11s + 34m 51s + 79m 52s`) |
| *Unstarted Stage 4 bleed* | `21:53:49Z` | `21:54:27Z` | *38s* | `@lead` dispatched Stage 4 + `@core` copied `stage-3/` (`2043689`) before `band stop --all` at `21:54:36Z`; removed in `240ec93` |
| **Full `room.json` text span** | `19:32:55Z` | `21:54:27Z` | **2h 21m 32s** | (`2h 22m 35s` in `usage.json`, `19:32:00Z`..`21:54:35Z`) |

### Distributed Agent Teamwork (`room.json` and `git log`)

- **Tool-call distribution (637 total agent tool calls; no seat > 37%):**
  - `@engine`: `235` tool calls (`36.9%`), `10` text messages, `6` commits (`engine <engine@factory.local>`, including `0c9950a` removing a 0-byte stray `plan.go.new`)
  - `@verifier`: `187` tool calls (`29.4%`), `10` text messages (strictly read-only on repo)
  - `@core`: `146` tool calls (`22.9%`), `14` text messages, `8` commits (`core <core@factory.local>`, including 2 stage-copy commits and the later-removed Stage 4 copy `2043689`)
  - `@lead`: `69` tool calls (`10.8%`), `18` text messages (zero code commits)
- **Complete directed `@handle` graph:** `110` unique `(message, target)` `@[[participant-id]]` pairs (`132` raw mentions) spanning **all 12 directed pairs** among the 4 seats (`lead <-> core`, `lead <-> engine`, `lead <-> verifier`, `core <-> engine`, `core <-> verifier`, `engine <-> verifier`).

---

## 6. How the Factory Caught and Recovered From Real Bad Results

Every catch below occurred autonomously during the submitted run and is traceable directly in [`room.json`](room.json) and `git log`:

1. **Stage 1 Import Schema Gap (`fe56deb` -> `c9b63f9`, code fix):**
   During its Stage 1 dry run, `@verifier` stripped the top-level `"day"` key from an exported state document and observed `POST /_test/import` returning `204` instead of `422` (Go JSON decoding silently defaulted the omitted integer to `0`). Within 38 seconds, `@core` fixed `stage-1/state.go` in commit `c9b63f9` to validate presence of every required top-level key (`format`, `version`, `reset`, `tokens`, `held_tokens`, `day`, `idempotency`, `engine`), rejecting missing keys with `422` without mutating state, and added a per-key regression test.
2. **Stage 2 Pushback, Spec Override & Check-Precedence Fix (`43d813d` -> `b814c44`, code fix):**
   `@verifier` caught that `POST /freezes` returned `404` for an unknown deployment before validating body shape, idempotency key, and `stale_time`. `@core` initially pushed back (`20:30:27Z`), arguing `43d813d` was already approved and a fix would require another full verification pass. Two seconds later (`20:30:29Z`), `@lead` overrode `@core` on spec grounds (citing Stage 1 section 4: body-carried IDs are state checks after body, repeated key, and `stale_time`) and converted it into a **blocking fix cycle**. `@core` fixed `ops.go` and `server.go` in `b814c44` (63 seconds later), audited all other Stage 2 endpoints, added 6 precedence tests, and `@verifier` re-ran Docker audits (`2,955` checks), `kill -9` durability (`27/27`), legacy import (`13/13`), simulator, and fresh isolated harness `checks/s2-02` before Stage 2 froze.
3. **Stage 3 Peer Hygiene Catch (`405829c`, pre-GO workspace cleanup):**
   Before `@lead` sent `GO`, `@core` inspected `git status` and flagged an untracked `-cpuprofile` test binary (`stage-3/engine.test`) left by `@engine`. `@engine` deleted it within 9 seconds and confirmed a clean tree before verification started.
4. **Stage 3 Race-Detector Test Failure (`405829c` -> `3fbb1b6`, test fix):**
   `@verifier` ran `go test -race ./...` on Stage 3 and caught `TestPlanLatencyAtMaxScale` (`stage-3/engine/engine_test.go:704`) failing at `739-749 ms` against a hard `250 ms` wall-clock assertion (it passed at `130 ms` without `-race`). `@lead` refused to freeze Stage 3 with a red `-race` suite, directed `@engine` to add build-tagged `race_on_test.go`/`race_off_test.go` without altering production code (`3fbb1b6`), and had `@verifier` confirm byte-identical production files (`git diff --name-only 405829c 3fbb1b6`), green `go test -race -count=1 ./...`, Docker smoke checks, and a fresh isolated harness run (`checks/s3-02`).

---

## 7. Optimization and Quality Results Across Stages 1 to 3

Rather than keeping the specification's myopic starting policy (which scores `0` on the Exposure rubric), `@engine` engineered a deterministic integer-arithmetic lookahead and packing planner (`stage-3/engine/plan.go`):
- **Bayesian survival-conditioned expected weight:** Computes expected daily risk across `h = nextOpen(deployment, day) + 7` days (explicitly accounting for maintenance windows and active freezes up to 60 days ahead), conditioning unflagged advisories' exploitation `likelihood` on survival up to `day` (`ExploitMean = 10` days), weighting exploited days `10x` and overdue days `5x`.
- **Shared-slot fleet packing:** Evaluates each `(package, release)` across all eligible deployments sharing a single slot while subtracting expected cost of any newly introduced exposures (`freshCosts`).
- **Bounded dependency-bundle search (Stage 3):** Solves coupled multi-package upgrades (`searchPool = 30000`, `rule4Search = 3000`) while obeying hard Rules 3 and 4 with zero violations across 530 brute-force random dependency worlds and all simulated quarters.

### Primary Evidence: `@verifier` Independent Black-Box Docker HTTP Simulator (`room.json`)

Every number in this table is recorded verbatim inside [`room.json`](room.json), run by `@verifier` against the built Docker image under `2 vCPU / 3 GiB` against `@verifier`'s own independent Python baseline comparators:

| Stage | Profiles & Seeds Tested by `@verifier` | Loss Reduction vs. Independent Baseline | Slowest HTTP Request | Docker RAM |
|---|---|---|---|---|
| **Stage 1** (`0c9950a`) | 5 default (`101-105`) + 2 max-scale (`201, 202`) | **43.2% to 63.3% lower** (`60.4%`, `63.3%` at max scale) | `55 ms` (`21 ms` max scale) | `45 MB` |
| **Stage 2** (`b814c44`) | 5 default (`101-105`) + 2 max-scale (`201, 202`) | **54.0% to 69.8% lower** (`69.8%`, `69.5%` at max scale) | `16 ms` (`8 ms` on `b814c44` re-verify) | `49 MB` |
| **Stage 3** (`3fbb1b6`) | Default `standard` (`101-103`), `shared` (`101, 102`), `staggered` (`101, 102`) + max-scale `standard` (`201`) | **51.5% to 80.3% lower** (`67.3%` at max-scale standard; `65.9%` on `3fbb1b6` shared `101`) | `61 ms` (`34-44 ms` max scale) | `345 MB` |

### Secondary Evidence: Reproducible `@engine` 38-Quarter In-Process Benchmark

Anyone cloning this repository can reproduce `@engine`'s multi-quarter planner comparison directly via `go run ./engine/cmd/bench` inside `stage-1/`, `stage-2/`, and `stage-3/`:

| Stage | Quarters Tested | Mean Loss Ratio (`engine / baseline`) | Loss Reduction Range | Upgrades Packed (Max-Scale Quarter) | In-Process `Plan()` Latency |
|---|---:|---:|---|---|---|
| **Stage 1** (`world_1`) | 10 (`default` + `largest`, seeds `101-505`) | **0.454** (**54.6% lower**) | `43.2%` to `63.3%` lower | `5,150` to `5,268` | `1.19 ms` p99 / `1.34 ms` max |
| **Stage 2** (`world_2`) | 10 (`default` + `largest`, seeds `101-505`) | **0.360** (**64.0% lower**) | `56.7%` to `69.7%` lower | `9,022` to `10,161` in ~2,612 slots | `1.62 ms` p99 / `1.72 ms` max |
| **Stage 3** (`world_3`) | 18 (`shared`, `staggered`, `standard` x `default` + `largest`) | **0.367** (**63.3% lower**) | `44.6%` to `74.5%` lower | `11,891` to `15,522` in ~2,600 slots | `64.6 ms` p99 / `82.5 ms` max (parallel bench; `23-25 ms` serial) |

*Latency transparency:* Under parallel 18-quarter benchmarking on 2-vCPU contention, Stage 3 `Plan()` peaked at `82.5 ms` (serial `Plan()` measured `23-25 ms`; an adversarial worst-case unit test peaked at `130-143 ms` without `-race`; `@core`'s max-scale HTTP test with daily `as_of` reads peaked at `102 ms` per `room.json`). Every measured request stayed ~10x below the `1,000 ms` timeout.

---

## 8. Standing Host Instructions Disclosure (Verbatim) and Known Limits

In accordance with the participant guide's rule on standing instructions outside the room, both generic host files active on the machine during the run are reproduced **verbatim** below. Neither mentions Exposure or any domain detail. They are kept out of `mandates/` because `harness check` requires every `.md` file in `mandates/` to match a configured Band seat with `Harness:` and `Model:` headers.

### Verbatim `~/.claude/CLAUDE.md`

```markdown
# How to work
- Use the built-in tools (Read, Grep, Glob, Edit, Write) to read, search and edit files. Don't use sed, cat, grep or python3 -c in the shell for that.
- For anything on the web, use WebSearch or WebFetch instead of curl.
- If data needs processing with code, write a small script file and run it instead of long inline one-liners.
- Keep shell commands short and single-purpose; avoid long chains of ; && and pipes.
```

### Verbatim Parent Directory `AGENTS.md`

```markdown
# Workspace Writing Rules

- Never use em dashes (`[U+2014]`) anywhere: not in chat replies, grant proposals, READMEs, markdown docs, UI copy, commit messages, or code comments.
- Use commas, colons, semicolons, parentheses, periods, or plain hyphens (`-`) for ranges and compound words instead.
```

*(In `AGENTS.md` on disk, `[U+2014]` is the literal Unicode U+2014 character; escaped here to keep this markdown file itself em-dash-free.)*

### Known Limits
1. **Stage 4 not attempted due to API budget:** After Stage 3 froze at `3fbb1b6` (`$56.76` spent on this run, `$24.42` on prior toy and practice runs), `$7` remained on our Anthropic API account, which was insufficient to finish Stage 4 cleanly. During the 47 seconds between Stage 3 freeze (`21:53:49Z`) and stopping all Band seats (`21:54:36Z`), `@lead` read `stage-4.md` and dispatched Stage 4 (`21:53:49Z` and `21:54:19Z`), and `@core` committed an unstarted `stage-4/` copy (`2043689` at `21:54:24Z`). We removed that unstarted copy cleanly in forward commit `240ec93` without rewriting Git history.
2. **One billing-recovery resume message during Stage 3 (`5m 06s` pause):** At `20:38:41Z`, both `@engine` and `@verifier` returned Anthropic `API Error: 400 You have reached your specified API usage limits`. After raising the billing limit 5 minutes 6 seconds later, we sent a single 10-word infrastructure message (`API billing limit increased after the 400 error; please resume.`) to `@engine` at `20:43:47Z`, with zero steering, hints, or approvals. Because only `@engine` was pinged, `@verifier` stayed idle until `@lead` sent Stage 3 `GO` at `21:17:42Z` (39 minutes later) and then completed its Stage 3 durability script and full verification serially.
3. **Verifier oracle bound:** `@verifier` explicitly noted in Stage 3 that its brute-force Rule 3/4 oracle tested 530 small random dependency worlds (covering diamonds, cycles, yanks, freezes, shared slots, and multiple ecosystems) and did not exhaustively brute-force adversarial 10-requirement chains.
4. **Stage 3 UI scope:** The `/dashboard` web UI satisfies the Stage 2 specification cleanly (zero external requests, responsive `1440x900` and `375x812`, 133 Chromium checks passed) and remained unchanged in Stage 3 (no extra Stage 3 `via` or `as_of` browser controls were specified or added).
