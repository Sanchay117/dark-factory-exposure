# Factory Architecture and Stand-Up Guide (`FACTORY.md`)

This document is a complete, self-contained blueprint to stand up our four-seat autonomous software factory in **Band Desktop** and point it at any multi-stage service specification. Every seat mandate in [`mandates/`](mandates/) is 100% generic (zero track-specific endpoints, schemas, or vocabulary).

---

## 1. Factory Topology and Ownership

We designed a **four-seat pipeline with clean file ownership and read-only adversarial verification**:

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

| Seat | Band Handle | Harness | Model & Effort | Git Author | Owned Paths | Forbidden Paths |
|---|---|---|---|---|---|---|
| **Lead** | `@lead` | Claude Code | `claude-sonnet-5-5`, `high` | (never commits code) | Coordination, contracts, stage freeze | All application source code |
| **Core** | `@core` | Claude Code | `claude-sonnet-5-5`, `high` | `core <core@factory.local>` | `stage-N/*.go`, `web/`, `Dockerfile`, `RUN.md`, stage folder copies | `stage-N/engine/**`, frozen earlier stages |
| **Engine** | `@engine` | Claude Code | `claude-opus-5-5`, `high` | `engine <engine@factory.local>` | `stage-N/engine/**` (domain model, parsers, solver, planner, unit tests, bench) | `stage-N/*.go`, `web/`, `Dockerfile`, frozen stages |
| **Verifier** | `@verifier` | Claude Code | `claude-sonnet-5-5`, `high` | (read-only on repo) | External `checks/` audit scripts, Playwright UI tests, isolated harness runs | All files inside result repository |

---

## 2. Why We Made These Design Choices

1. **Split Implementation Along Clean Package Boundaries (`@core` vs. `@engine`):**
   Most single-implementer factories bottleneck serially or create merge conflicts when two seats touch the same files. Separating transport/validation/WAL/UI (`@core`) from domain semantics/optimization (`@engine`) via a frozen Go package contract written by `@lead` allowed both seats to code, test, and commit in parallel on every stage with zero merge conflicts and unambiguous per-seat Git history.
2. **Asymmetric Model Allocation (3x Sonnet 5.5 + 1x Opus 5.5):**
   Allocating `claude-opus-5-5` (high effort) specifically to `@engine` concentrated frontier reasoning on custom version grammars, dependency-bundle search, historical reconstruction, and lookahead optimization, while `claude-sonnet-5-5` (high effort) kept orchestration, strict HTTP/WAL engineering, UI craft, and adversarial black-box QA fast and cost-effective.
3. **Parallel Adversarial Verification (`@verifier` Never Writes Production Code):**
   Because only 3% to 9% of graded tests ship at kickoff, a green harness run proves almost nothing. By dispatching the full spec to `@verifier` at minute zero alongside `@core` and `@engine`, `@verifier` spent the build window authoring independent black-box Python audit suites (`1,158` to `2,955` checks per stage), crash-durability harnesses (`docker kill -s KILL` under 30 concurrent writers), headless Chromium UI tests, and independent baseline comparators, ready to execute the moment `@lead` gave `GO`.
4. **Go Standard Library Single Binary (`Dockerfile` + Offline Runtime):**
   `lead.md` defaults to Go standard library with fsync'd write-ahead persistence when specs demand low latency, strict concurrency, crash durability, and offline containers. The resulting services built in ~6 seconds, consumed `45 MB` to `345 MB` RAM (well below the 3 GiB limit), ran with zero third-party packages or external CDN requests, and answered worst-case planning calls in `1.34 ms` to `82.5 ms` (versus the `1,000 ms` timeout).
5. **Strict Stage Isolation and Anti-Overshoot Discipline:**
   `@lead` opens ONLY `stage-N.md` until `stage-N/` passes all six verification gates and freezes. Earlier stage directories are diff-checked byte-for-byte against their frozen hashes before approving stage `N+1`.

---

## 3. Stand-Up Guide (Reproduce This Factory From Scratch)

Another team can deploy this exact factory on any multi-stage challenge in ~15 minutes.

### Prerequisites
- macOS or Linux with **Band Desktop** installed and signed in (`band doctor` green)
- **Claude Code** CLI installed (`claude --version`) and authenticated (Anthropic API key in `~/.claude/settings.json` or subscription login)
- **Docker** daemon running (`docker version`)
- **Go 1.22+** (optional locally for fast unit tests; also bundled in container builds)
- **Python 3.12+** virtual environment for the event harness (and Playwright Chromium if checking browser UIs)

### Step 1: Prepare Clean Workspace and Result Repo
Keep the result repository separate from the kickoff harness and from any previous practice workspaces:

```sh
mkdir -p <WORKSPACE>/band-work/result <WORKSPACE>/band-work/checks
git -C <WORKSPACE>/band-work/result init -b main
git -C <WORKSPACE>/band-work/result config user.name "lead"
git -C <WORKSPACE>/band-work/result config user.email "lead@factory.local"
```

Verify any local agent project memory directory (`~/.claude/projects/<escaped-workspace>/memory/`) is empty before a graded run so zero prior context leaks into the room.

### Step 2: Create the Four Seats in Band Desktop
Create four Claude Code agents in Band Desktop (`lead`, `core`, `engine`, `verifier`) with:
- **Runtime:** Claude Code (`This Device`, `Use my Claude setup` / `local_config`, Auto permissions)
- **Working directory (`--spawn-cwd`):** `<WORKSPACE>`
- **Models and effort:**
  - `lead`: `claude-sonnet-5-5`, effort `high`
  - `core`: `claude-sonnet-5-5`, effort `high` (Git author `core <core@factory.local>`)
  - `engine`: `claude-opus-5-5`, effort `high` (Git author `engine <engine@factory.local>`)
  - `verifier`: `claude-sonnet-5-5`, effort `high`
- **Owner instructions:** Load the exact matching file from [`mandates/`](mandates/) (`lead.md`, `core.md`, `engine.md`, `verifier.md`) into each seat.

Using the Band CLI, the templates and instructions can be scripted identically:

```sh
band runtime template set --as <user>/lead     --runtime-model sonnet --runtime-effort high --spawn-cwd <WORKSPACE>
band runtime template set --as <user>/core     --runtime-model sonnet --runtime-effort high --spawn-cwd <WORKSPACE> --git-author-name core --git-author-email core@factory.local
band runtime template set --as <user>/engine   --runtime-model opus   --runtime-effort high --spawn-cwd <WORKSPACE> --git-author-name engine --git-author-email engine@factory.local
band runtime template set --as <user>/verifier --runtime-model sonnet --runtime-effort high --spawn-cwd <WORKSPACE>

for s in lead core engine verifier; do
  band agent instructions set --as <user>/$s --instructions-stdin < mandates/$s.md
done
```

### Step 3: Create One Fresh Room and Dispatch Once
1. Create a fresh Band room with all four seats (`lead`, `core`, `engine`, `verifier`) plus yourself.
2. Start `caffeinate -dims` (macOS) so the host does not sleep during long runs.
3. Send **one** opening message mentioning **ONLY `@lead`** containing:
   - Absolute paths to the workspace root, kickoff/harness directory, Harness Python interpreter, result repository, and checks directory.
   - Ordered list of stage spec file paths (and any local simulator/scoring helper paths), instructing `@lead` to open each stage's files ONLY when that stage begins.
   - Reminder to wait for both `@core` and `@engine` before running serial Docker/harness verification, and to never ask the human for input after dispatch.
4. Go hands-off. `@lead` coordinates every stage through freeze via literal `@handle` handoffs.

### Step 4: Export Artifacts and Verify on a Fresh Clone
1. Download the unchanged full room session from Band Web Console (`⋮ -> Prepare full room transcript -> Download -> Download full session`) and save as `room.json`.
2. Generate `usage.json` from the session logs:
   ```sh
   python -m harness usage <WORKSPACE>/band-work/final-run --out <RESULT_REPO>/usage.json
   ```
3. Copy `mandates/*.md`, write `README.md` and `FACTORY.md`, commit, clone into a fresh directory, and run:
   ```sh
   python -m harness check /tmp/fresh-clone --track <track>
   python -m harness run --track <track> --repo /tmp/fresh-clone --all --mode isolated
   ```

---

## 4. What We Tried That Failed (Pre-Submission Practice Lessons)

Before launching our clean submitted room (`Exposure`), we ran two unscored rehearsal runs and turned every failure into a generic mandate upgrade:

1. **Toy Track Rehearsal (`toy`, Stages 1 to 3, 11 min, `$5.68`):**
   - *Failure 1:* Mentioning multiple seats in the opening prompt woke all four agents simultaneously before `@lead` had written the contract. **Fix:** Opening dispatch addresses `@lead` exclusively; `@lead` fans out parallel work once contracts are ready.
   - *Failure 2:* macOS idle sleep paused Band workers mid-Stage 4. **Fix:** Run `caffeinate -dims` during autonomous runs.
2. **Exposure Practice Run #1 (Stage 1 + partial Stage 2, `$18.74`, hit `$25` cap):**
   - *Failure 3 (Double Verification Burn):* `@verifier` ran full Docker + isolated harness checks twice on Stage 1 (once on `@core`'s commit before `@engine`'s optimizer landed, and again after). **Fix:** Updated `lead.md` Step 3 to hold `@verifier`'s `GO` until **both** `@core` and `@engine` commit their complete stage work.
   - *Failure 4 (Excessive Benchmark Matrix):* `@verifier` simulated 44 full quarters during Stage 1 verification, burning ~15 minutes and extra tokens. **Fix:** Updated `engine.md` and `verifier.md` Gate C to benchmark **3 to 5 fresh seeds per profile plus 1 max-scale stress run**, preserving statistical confidence while cutting wall-clock time.
   - *Failure 5 (Plain-Text Status Labels):* Early UI status indicators rendered unstyled text without clear visual separation. **Fix:** Added explicit rendered indicator/badge verification to `core.md` and `verifier.md` Gate D.
   - *Failure 6 (Uniform Git Author):* Commits initially landed under the host default Git user, obscuring seat attribution. **Fix:** Pinned explicit `git -c user.name="core"` and `git -c user.name="engine"` authorship in `core.md` and `engine.md`.

---

## 5. Measured Cost, Time, and Workload Distribution

All numbers below come directly from [`usage.json`](usage.json) (`harness.usage.review()` returns `model_flags: ""`) and [`room.json`](room.json).

### Model Spend (`usage.json`)

| Model | Seats | Sessions | Input Tokens | Cache Write | Cache Read | Output Tokens | First Timestamp (UTC) | Last Timestamp (UTC) | First-Party Cost (USD) |
|---|---|---:|---:|---:|---:|---:|---|---|---:|
| `claude-sonnet-5-5` | `@lead`, `@core`, `@verifier` | 3 | 902 | 5,277,561 | 80,148,262 | 471,542 | `2026-12-19T19:32:00Z` | `2026-12-19T21:54:35Z` | **$25.93** |
| `claude-opus-5-5` | `@engine` | 1 | 444 | 2,451,291 | 61,678,684 | 311,994 | `2026-12-19T19:33:05Z` | `2026-12-19T21:54:24Z` | **$30.83** |
| **Total** | **4 seats** | **4** | **1,346** | **7,728,852** | **141,826,946** | **783,536** | `19:32:00Z` | `21:54:35Z` | **$56.76** |

### Stage Delivery Timeline (`room.json`)

| Stage | Start (UTC) | Freeze Commit & Time (UTC) | Elapsed | Notes |
|---|---|---|---|---|
| **Stage 1** | `19:32:55Z` | `0c9950a` at `19:59:06Z` | **26 min** | Includes `@core` fix `c9b63f9` + lookahead planner + full isolated verification |
| **Stage 2** | `19:59:33Z` | `b814c44` at `20:33:57Z` | **34 min** | Includes 4 ecosystems, `/dashboard` Chromium audit, blocking freeze-precedence fix `b814c44` |
| **Stage 3** | `20:34:23Z` | `3fbb1b6` at `21:53:49Z` | **79 min** | Includes 4 min Anthropic 400 billing pause (`20:38:40Z`..`20:43:47Z`), 18-quarter bench, race-test fix `3fbb1b6` |
| **Total** | `19:32:55Z` | `21:54:27Z` (last text) | **2h 21m 32s** | (`2h 22m 35s` in `usage.json`) |

### Distributed Agent Teamwork (`room.json` and `git log`)

- **Tool-call distribution (637 total agent tool calls, no seat > 37%):**
  - `@engine`: `235` tool calls (`36.9%`), `10` text messages, `6` commits (`engine <engine@factory.local>`)
  - `@verifier`: `187` tool calls (`29.4%`), `10` text messages (strictly read-only on repo)
  - `@core`: `146` tool calls (`22.9%`), `14` text messages, `8` commits (`core <core@factory.local>`)
  - `@lead`: `69` tool calls (`10.8%`), `18` text messages (zero code commits)
- **Complete directed `@handle` graph:** `110` directed `@[[participant-id]]` mentions spanning **all 12 directed pairs** among the 4 seats (`lead <-> core`, `lead <-> engine`, `lead <-> verifier`, `core <-> engine`, `core <-> verifier`, `engine <-> verifier`).

---

## 6. How the Factory Caught and Recovered From Real Bad Results

Every catch below occurred autonomously during the submitted run and is traceable directly in [`room.json`](room.json) and `git log`:

1. **Stage 1 Import Schema Gap (`fe56deb` -> `c9b63f9`):**
   During its Stage 1 dry run, `@verifier` stripped the top-level `"day"` key from an exported state document and observed `POST /_test/import` returning `204` instead of `422` (Go JSON decoding silently defaulted the omitted integer to `0`). `@core` immediately fixed `stage-1/state.go` in commit `c9b63f9` to validate presence of every required top-level key (`format`, `version`, `reset`, `tokens`, `held_tokens`, `day`, `idempotency`, `engine`), rejecting missing keys with `422` without mutating state, and added a regression test removing each key in turn.
2. **Stage 2 Check-Precedence Violation (`43d813d` -> `b814c44`):**
   `@verifier` caught that `POST /freezes` checked unknown deployment existence (`404`) before validating body, idempotency key, and `stale_time` (violating section 4 check order for body-carried IDs). Even though `@verifier` logged it as a residual note, `@lead` reviewed the spec, promoted it to a **blocking fix cycle**, routed it to `@core`, waited for fix commit `b814c44` (moving deployment lookup to the state-check phase plus unit tests), and required `@verifier` to re-run Docker audits, `kill -9` durability, legacy import, simulator, and fresh isolated harness `checks/s2-02` before freezing Stage 2.
3. **Stage 3 Peer Hygiene Catch (`405829c`):**
   Before `@lead` sent `GO`, `@core` inspected `git status` and flagged an untracked `-cpuprofile` test binary (`stage-3/engine.test`) left by `@engine`. `@engine` deleted it within 9 seconds and confirmed a clean tree before verification began.
4. **Stage 3 Race-Detector Test Failure (`405829c` -> `3fbb1b6`):**
   `@verifier` ran `go test -race ./...` on Stage 3 and caught `TestPlanLatencyAtMaxScale` (`stage-3/engine/engine_test.go:704`) failing at `739-749 ms` against a hard `250 ms` wall-clock assertion (it passed at `130 ms` without `-race`). `@lead` refused to freeze Stage 3 with a red `-race` suite, instructed `@engine` to make a test-only fix (`race_on_test.go` / `race_off_test.go` build tags) without altering production code, and had `@verifier` confirm byte-identical production files (`git diff --name-only 405829c 3fbb1b6`), green `go test -race -count=1 ./...`, Docker smoke checks, and a fresh isolated harness run (`checks/s3-02`).

---

## 7. Optimization and Quality Results Across Stages 1 to 3

Rather than keeping the specification's myopic starting policy (which scores `0` on the Exposure rubric), `@engine` engineered a deterministic integer-arithmetic lookahead and packing planner (`stage-3/engine/plan.go`):
- **Bayesian survival-conditioned expected weight:** Computes expected daily risk across `h = nextOpen(deployment, day) + 7` days (explicitly accounting for maintenance windows and active freezes up to 60 days ahead), conditioning unflagged advisories' exploitation `likelihood` on survival up to `day` (`ExploitMean = 10` days), weighting exploited days `10x` and overdue days `5x`.
- **Shared-slot fleet packing:** Evaluates each `(package, release)` across all eligible deployments sharing a single slot while subtracting expected cost of any newly introduced exposures (`freshCosts`).
- **Bounded dependency-bundle search (Stage 3):** Solves coupled multi-package upgrades (`searchPool = 30000`, `rule4Search = 3000`) while obeying hard Rules 3 and 4 with zero violations across 530 brute-force random dependency worlds and 18 full quarters.

### Benchmark Summary (Measured Against Independent Baseline Policy)

| Stage | Quarters Tested | Mean Loss Ratio (`engine / baseline`) | Loss Reduction Range | Upgrades Packed (Max-Scale Quarter) | Plan Latency (p99 / max) |
|---|---:|---:|---|---|---|
| **Stage 1** (`world_1`) | 10 (`default` + `largest`, seeds 101-505) | **0.454** (**54.6% lower**) | `43.2%` to `63.3%` lower | `5,150` to `5,268` | `1.19 ms` / `1.34 ms` |
| **Stage 2** (`world_2`) | 10 (`default` + `largest`, seeds 101-505) | **0.360** (**64.0% lower**) | `56.7%` to `69.7%` lower | `9,022` to `10,161` in ~2,612 slots | `1.62 ms` / `1.72 ms` |
| **Stage 3** (`world_3`) | 18 (`shared`, `staggered`, `standard` x `default` + `largest`) | **0.367** (**63.3% lower**) | `44.6%` to `74.5%` lower (up to `80.3%` on verifier seed 102) | `11,891` to `15,522` in ~2,600 slots | `64.6 ms` / `82.5 ms` |

---

## 8. Standing Host Instructions Disclosure and Known Limits

In accordance with the participant guide's rule on standing instructions outside the room:
1. **Generic host files active during the run (neither mentions any track or domain detail):**
   - `~/.claude/CLAUDE.md` (4 lines of generic tool hygiene: avoid `grep` over huge dirs when `rg` exists, prefer concise reads, avoid leaking secrets, keep commands clean).
   - Parent directory `AGENTS.md` (2 lines of writing style: never use em dashes; use commas, colons, semicolons, parentheses, periods, or hyphens instead).
   - Both files are omitted from `mandates/` because `harness check` requires every `.md` file in `mandates/` to represent a configured Band seat with `Harness:` and `Model:` headers.
2. **Stage 4 not attempted due to API budget:** After Stage 3 froze at `3fbb1b6` (`$56.76` spent on this run, `$24.42` on prior practice runs), `$7` remained on our Anthropic API account, which was insufficient to complete Stage 4 cleanly. All four seats were stopped immediately; the unstarted 16-second `stage-4/` copy (`2043689`) was removed in forward commit `240ec93` without rewriting Git history.
3. **One billing-recovery resume message during Stage 3:** At `2026-12-19T20:38:40Z`, `@engine` and `@verifier` returned Anthropic `API Error: 400 You have reached your specified API usage limits`. After raising the billing limit, we sent a single 10-word infrastructure message (`API billing limit increased after the 400 error; please resume.`) to `@engine` at `20:43:47Z`, with zero steering, hints, or approvals.
4. **Verifier oracle bound:** `@verifier` explicitly noted in Stage 3 that its brute-force Rule 3/4 oracle tested 530 small random dependency worlds (covering diamonds, cycles, yanks, freezes, shared slots, and multiple ecosystems) and did not exhaustively brute-force adversarial 10-requirement chains.
