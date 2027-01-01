# rla Benchmarks

Unified benchmark report for **rla** (`really-light-agent`), covering both **real-world task execution** (440 runs across 2 models, 2 suites, and 4 harnesses, plus a K=3 variance check) and **idle / startup lightness** (20 idle frontends and `"hello"` tokens using `tiktoken o200k_base`) on the **exact same four harness versions**.

- **Host machine**: Intel Core i5-14600K (20 logical CPUs), 31 GiB RAM, Linux `7.3.4-arch1-2` (Arch Linux), Docker `29.9.3`.
- **Measurement window**: Part 1 and Part 2 primary 4-harness measurements ran **2026-12-30 to 2026-12-31** on the exact same binaries (broader ecosystem reference in Part 2 was measured **2026-12-23 to 2026-12-26** on the same machine).

- [Part 1 — Task Benchmark (440 runs)](#part-1--task-benchmark-440-runs)
  - [Overall Summary (110 tasks per harness)](#overall-summary-110-tasks-per-harness)
  - [Cross-Suite Common-Pass Paired Tokens](#cross-suite-common-pass-paired-tokens)
  - [Per-Suite Results](#per-suite-results)
  - [Outlier K=3 Variance Check](#outlier-k3-variance-check)
  - [Selected Tasks](#selected-tasks)
  - [Tool Usage & Methodology](#tool-usage--methodology)
- [Part 2 — Lightness Benchmark (20 Idle Frontends & "hello" Tokens)](#part-2--lightness-benchmark-20-idle-frontends--hello-tokens)
  - [Primary 4-Harness Comparison (Same Versions as Part 1)](#primary-4-harness-comparison-same-versions-as-part-1)
  - [Broader Ecosystem Reference](#broader-ecosystem-reference)
  - [Methodology, Token Breakdowns & Caveats](#methodology-token-breakdowns--caveats)
- [Archive](#archive)

---

## Part 1 — Task Benchmark (440 runs)

Single-run (`K=1`) 2 × 2 × 4 matrix across 4 suites (110 tasks per harness, 440 runs total):

- **Harnesses (4 — identical versions in Part 1 and Part 2)**:
  - **`rla` `v0.6.1`** — 7 built-in tools enabled by default (`read`, `bash`, `edit`, `write`, `web_fetch`, `web_search`, `browser`), embedded fallback root CA certificates (`tb-luna` ran `v0.6.0`, which exposed a 2-minute streaming HTTP client timeout bug fixed in `v0.6.1`; the other three suites and K=3 ran `v0.6.1`).
  - **`pi` `1.12.0`** — 4 built-in tools (`read`, `bash`, `edit`, `write`).
  - **`opencode` `v2.4.3`** — 12 built-in tools (`shell`, `read`, `edit`, `write`, `glob`, `grep`, `subagent`, `webfetch`, `websearch`, `execute`, `question`, `skill`).
  - **`codex` `0.179.0`** — Rust CLI via native OpenAI / Responses API.
- **Suites (4 shorthand labels used throughout)**:
  - **`tb-luna`**: Terminal-Bench 2.0 (30 tasks) × Codex `gpt-6-luna` (`xhigh`)
  - **`tb-ds`**: Terminal-Bench 2.0 (30 tasks) × DeepSeek V4.1 Flash (`high`)
  - **`swe-luna`**: SWE-bench-Live (25 valid tasks) × Codex `gpt-6-luna` (`xhigh`)
  - **`swe-ds`**: SWE-bench-Live (25 valid tasks) × DeepSeek V4.1 Flash (`high`)

> **Formatting & accounting rules**: Tables bold **only the best value in each metric column** (with `rla` bolded in the Harness column for readability). Totals and costs are summed from exact integer token counts before rounding to `0.01M` / `$0.01`. `Cache Hit = cache_read / total_input` (where `total_input = uncached_input + cache_read`). `Output` includes reasoning tokens uniformly across all four harnesses (`opencode`'s JSON stream reports `output` and `reasoning` separately, so both are summed into billable `Output` and `Total Tokens` to match `rla`, `pi`, and `codex`).

### Overall Summary (110 tasks per harness)

| Harness | Pass / Total | Total Tokens | Uncached In | Cached In | Output (incl. reasoning) | Model Calls | Tool Calls | Cache Hit | DeepSeek Cost (list / off-peak) | Container RAM (avg) | Container CPU (avg) |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| **`rla`** `v0.6.1` (7 tools) | 62 / 110 (56.4%) | 36.99M | **2.11M** | 33.72M | 1.15M | 1,670 | 2,071 | 0.941 | $1.21 / $0.61 | **62 MiB** | 11.0% |
| `pi` `1.12.0` (4 tools) | **64 / 110 (58.2%)** | **34.34M** | 2.63M | **30.81M** | 0.90M | 1,554 | **1,913** | 0.921 | $1.26 / $0.63 | 119 MiB | 11.4% |
| `opencode` `v2.4.3` (12 tools) | 62 / 110 (56.4%) | 42.52M | 2.50M | 39.15M | **0.87M** | **1,490** | 2,038 | 0.940 | **$1.15 / $0.58** | 304 MiB | 19.1% |
| `codex` `0.179.0` | 62 / 110 (56.4%) | 78.75M | 2.91M | 74.30M | 1.54M | 1,922 | 3,108 | **0.962** | $2.24 / $1.12 | 112 MiB | **10.4%** |

- **Pass rates** sit within a 2-task band (`62–64 / 110`, 56.4%–58.2%), within single-run variance.
- **Uncached input & container RAM**: `rla` recorded the lowest uncached input (`2.11M` total) and lowest average container RAM (`62 MiB`) in **all four suites**.
- **DeepSeek USD cost** covers the 55 DeepSeek tasks (`tb-ds` + `swe-ds`) at uniform DeepSeek list rates (`$0.30/M` uncached input, `$0.006/M` cached input, `$1.20/M` billable output; off-peak = `0.5x`). Because cached input is heavily discounted, `opencode` (`$1.15`), `rla` (`$1.21`), and `pi` (`$1.26`) are within ~9% on DeepSeek API cost, while `codex` (`$2.24`) costs **1.85x** `rla`. Codex `gpt-6-luna` suites (`tb-luna` + `swe-luna`) ran on flat Codex Plus subscription quota and have no per-token USD figure.

### Cross-Suite Common-Pass Paired Tokens

All common-pass tasks are retained with **zero manual outlier exclusions**. Alongside raw summed tokens (weighted by largest tasks), we report the **geometric mean of per-task token ratios** (`geomean(rla_i / other_i)` — every task carries equal weight, symmetric and invariant to inversion) and **per-task win rate** (fraction of common-pass tasks where `rla` used fewer tokens):

| Comparison | Common-Pass Tasks | Raw Sum (`rla` vs other) | Per-Task Geomean (`rla` vs other) | `rla` Cheaper (Win Rate) |
| --- | ---: | ---: | ---: | ---: |
| `rla` vs `pi` | 57 | `17.68M` vs `15.07M` (+17.3%) | **-13.5%** | **32 / 57 (56%)** |
| `rla` vs `opencode` | 56 | `16.01M` vs `14.45M` (+10.8%) | **-45.4%** | **43 / 56 (77%)** |
| `rla` vs `codex` | 54 | `9.32M` vs `25.44M` (**-63.4%**) | **-67.3%** | **51 / 54 (94%)** |

Why `rla` vs `pi` and `rla` vs `opencode` flip between Raw Sum (`+17.3%`, `+10.8%`) and Geomean (`-13.5%`, `-45.4%`): one single `tb-ds` run (`schemelike-metacircular-eval`: `rla 6.80M` vs `pi 0.41M`, `opencode 1.53M`) dominates the unweighted sum across all 56–57 tasks (see [Outlier K=3 Variance Check](#outlier-k3-variance-check)). `rla` wins the per-task Geomean against **all three competitors in all four suites (12 / 12 pairings)** without dropping a single task.

### Per-Suite Results

#### 1. `tb-luna` — Terminal-Bench 2.0 (30 tasks) × Codex `gpt-6-luna` (`xhigh`)

| Harness | Pass / Total | Total Tokens | Uncached In | Cached In | Output | Calls | Tools | Cache Hit | Container RAM (avg) | Container CPU (avg) | Paired vs `rla` (Raw / Geomean) |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| **`rla`** (`v0.6.0`) | 21 / 30 | 3.21M | **0.29M** | 2.70M | 0.22M | 334 | 400 | 0.902 | **58 MiB** | **9.9%** | — |
| `pi` `1.12.0` | 21 / 30 | **2.77M** | 0.34M | **2.27M** | **0.15M** | 273 | **311** | 0.871 | 92 MiB | 10.0% | `rla` -2.2% / -12.2% (`n=19`, 10/19 wins) |
| `opencode` `v2.4.3` | 20 / 30 | 5.10M | 0.42M | 4.50M | 0.18M | 288 | 347 | 0.915 | 266 MiB | 15.0% | `rla` -59.6% / -60.3% (`n=18`, 16/18 wins) |
| `codex` `0.179.0` | **23 / 30** | 5.58M | 0.40M | 5.00M | 0.18M | **253** | 434 | **0.926** | 108 MiB | 10.5% | `rla` -38.8% / -66.7% (`n=20`, 19/20 wins) |

#### 2. `tb-ds` — Terminal-Bench 2.0 (30 tasks) × DeepSeek V4.1 Flash (`high`)

| Harness | Pass / Total | Total Tokens | Uncached In | Cached In | Output | Calls | Tools | Cache Hit | Est. List Cost | Container RAM (avg) | Container CPU (avg) | Paired vs `rla` (Raw / Geomean) |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| **`rla`** (`v0.6.1`) | 24 / 30 | 11.12M | **0.35M** | 10.42M | 0.36M | 374 | 383 | 0.968 | $0.60 | **82 MiB** | 17.0% | — |
| `pi` `1.12.0` | 26 / 30 | **5.86M** | 0.52M | **5.02M** | 0.32M | 294 | **325** | 0.906 | $0.57 | 110 MiB | 16.3% | `rla` +121.7% / -7.1% (`n=23`, 13/23 wins) |
| `opencode` `v2.4.3` | **27 / 30** | 6.32M | 0.40M | 5.68M | **0.23M** | **274** | **325** | 0.934 | **$0.44** | 267 MiB | 25.5% | `rla` +75.0% / -39.2% (`n=24`, 17/24 wins) |
| `codex` `0.179.0` | 25 / 30 | 19.01M | 0.46M | 17.94M | 0.60M | 555 | 618 | **0.975** | $0.97 | 101 MiB | **14.2%** | `rla` -73.1% / -71.1% (`n=22`, 21/22 wins) |

#### 3. `swe-luna` — SWE-bench-Live (25 valid tasks) × Codex `gpt-6-luna` (`xhigh`)

| Harness | Pass / Total | Total Tokens | Uncached In | Cached In | Output | Calls | Tools | Cache Hit | Container RAM (avg) | Container CPU (avg) | Paired vs `rla` (Raw / Geomean; small `n`) |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| **`rla`** (`v0.6.1`) | 6 / 25 | **10.86M** | **0.65M** | **9.89M** | 0.32M | 556 | 736 | 0.938 | **49 MiB** | 5.9% | — |
| `pi` `1.12.0` | 6 / 25 | 13.17M | 0.72M | 12.29M | 0.17M | 597 | **672** | 0.945 | 99 MiB | **4.7%** | `rla` -30.6% / -20.5% (`n=5`, 3/5 wins) |
| `opencode` `v2.4.3` | 6 / 25 | 12.85M | 0.78M | 11.91M | **0.16M** | 465 | 740 | 0.939 | 338 MiB | 11.0% | `rla` +6.1% / -2.3% (`n=5`, 3/5 wins) |
| `codex` `0.179.0` | **7 / 25** | 16.01M | 0.80M | 15.03M | 0.19M | **462** | 885 | **0.950** | 129 MiB | 5.2% | `rla` -34.0% / -37.3% (`n=5`, 5/5 wins) |

*(Small-sample note: all `swe-luna` paired comparisons rest on `n=5` common-pass tasks, so individual tasks strongly affect the percentages.)*

#### 4. `swe-ds` — SWE-bench-Live (25 valid tasks) × DeepSeek V4.1 Flash (`high`)

| Harness | Pass / Total | Total Tokens | Uncached In | Cached In | Output | Calls | Tools | Cache Hit | Est. List Cost | Container RAM (avg) | Container CPU (avg) | Paired vs `rla` (Raw / Geomean) |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| **`rla`** (`v0.6.1`) | **11 / 25** | **11.79M** | **0.82M** | **10.72M** | **0.25M** | 406 | **552** | 0.929 | **$0.61** | **55 MiB** | **10.3%** | — |
| `pi` `1.12.0` | **11 / 25** | 12.54M | 1.05M | 11.23M | 0.26M | **390** | 605 | 0.914 | $0.69 | 183 MiB | 14.0% | `rla` -27.9% / -25.4% (`n=10`, 6/10 wins) |
| `opencode` `v2.4.3` | 9 / 25 | 18.26M | 0.91M | 17.06M | 0.29M | 463 | 626 | 0.949 | $0.72 | 363 MiB | 24.5% | `rla` -21.8% / -43.7% (`n=9`, 7/9 wins) |
| `codex` `0.179.0` | 7 / 25 | 38.15M | 1.26M | 36.33M | 0.57M | 652 | 1,171 | **0.967** | $1.27 | 111 MiB | 10.8% | `rla` -68.1% / -71.4% (`n=7`, 6/7 wins; small `n`) |

### Outlier K=3 Variance Check

Independent 3-trial rerun on `schemelike-metacircular-eval` (DeepSeek V4.1 Flash, `high`), investigating the single `tb-ds` run where `rla` used `6.80M` vs `pi`'s `0.41M`:

| Harness | Pass / Total | Trial 1 | Trial 2 | Trial 3 | Mean (all trials) | Mean (passing trials only) | Observed Range (incl. `tb-ds`) |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| **`rla`** (`v0.6.1`) | **3 / 3** | PASS · 2.51M | PASS · 1.88M | PASS · 4.59M | **2.99M** | **2.99M** | `1.88M – 6.80M` (3.6x) |
| `pi` `1.12.0` | 2 / 3 | FAIL · 5.92M (timeout) | PASS · 4.76M | PASS · 2.39M | 4.36M | 3.58M | `0.41M – 5.92M` (14.4x) |

- Across all 3 K=3 trials, `rla` averaged **31.3% fewer tokens** (`2.99M` vs `4.36M`); restricted strictly to **passing trials**, `rla` averaged **16.3% fewer tokens** (`2.99M` vs `3.58M`).
- Including the original `tb-ds` trial, `pi` spanned **14.4x** (`0.41M–5.92M`) and `rla` spanned **3.6x** (`1.88M–6.80M`) on the exact same task — illustrating how noisy single-run (`K=1`) summed token totals are.

### Selected Tasks

#### Terminal-Bench 2.0 (30 tasks, 10 categories; 25 medium + 5 hard)

| Category | Tasks (`*` = hard) |
| --- | --- |
| Software Engineering (7) | `cancel-async-tasks`*, `code-from-image`, `git-leak-recovery`, `headless-terminal`, `polyglot-c-py`, `schemelike-metacircular-eval`, `torch-tensor-parallelism`* |
| Security (7) | `break-filter-js-from-html`, `filter-js-from-html`, `fix-code-vulnerability`*, `openssl-selfsigned-cert`, `password-recovery`*, `sanitize-git-repo`, `vulnerable-secret` |
| Debugging (3) | `build-cython-ext`, `custom-memory-heap-crash`, `sqlite-db-truncate` |
| Data Processing (3) | `log-summary-date-ranges`, `multi-source-data-merger`, `regex-log` |
| File Operations (3) | `db-wal-recovery`, `extract-elf`, `large-scale-text-editing` |
| System Administration (3) | `git-multibranch`, `nginx-request-logging`, `sqlite-with-gcov` |
| Data Science (1) | `query-optimize` |
| Machine Learning (1) | `llm-inference-batching-scheduler`* |
| Personal Assistant (1) | `constraints-scheduling` |
| Scientific Computing (1) | `modernize-scientific-stack` |

#### SWE-bench-Live (25 valid tasks)

- `aws-cloudformation__cfn-lint-3805`
- `aws-cloudformation__cfn-lint-3862`
- `beancount__beancount-931`
- `conan-io__conan-17292`
- `conan-io__conan-17708`
- `cyclotruc__gitingest-115`
- `deepset-ai__haystack-9027`
- `hiyouga__llama-factory-7505`
- `instructlab__instructlab-2526`
- `instructlab__instructlab-2886`
- `joke2k__faker-2173`
- `keras-team__keras-20534`
- `matplotlib__matplotlib-29431`
- `pdm-project__pdm-3255`
- `pdm-project__pdm-3314`
- `projectmesa__mesa-2605`
- `pvlib__pvlib-python-2286`
- `pvlib__pvlib-python-2291`
- `pylint-dev__pylint-10062`
- `python-control__python-control-1064`
- `python-control__python-control-1142`
- `reflex-dev__reflex-4563`
- `run-llama__llama_deploy-356`
- `scrapy-plugins__scrapy-splash-324`
- `streamlink__streamlink-6338`

Excluded from the original 30-task subset as `gold_invalid` (official gold patch fails in the official container): `huggingface__smolagents-843`, `privacyidea__privacyidea-4223`, `pypsa__pypsa-1091`, `pypsa__pypsa-1195`, `urllib3__urllib3-3527`.

### Tool Usage & Methodology

- **Structured tools & zero web leakage**: On `gpt-6-luna`, `rla` naturally adopts structured file tools (`swe-luna`: `bash 358`, `read 266`, `edit 112`; `tb-luna`: `bash 256`, `read 73`, `edit 40`, `write 31`), and `opencode v2.4.3` similarly uses `read`/`grep`/`glob`/`patch`/`shell`. On DeepSeek V4.1 Flash, all four harnesses skew heavily toward shell execution. No web/browser tools were invoked in any offline task (`web = 0` across all 440 runs).
- **Cross-model stability**: `codex` scored 1–2 tasks higher on its native `gpt-6-luna` model, but on DeepSeek V4.1 Flash its heavier prompt and tool schema drove `swe-ds` usage up to `38.15M` tokens (3.24x `rla`) and `$1.27` list cost (2.08x `rla`) with 7/25 passes.
- **Completion & infra notes**:
  - Containers ran with **2 CPUs / 8 GiB RAM** on Terminal-Bench 2.0 (raised from TB2's 1 CPU / 2 GiB default for harness + build headroom) and **4 CPUs / 16 GiB RAM** on SWE-bench-Live, each with a 30-minute per-task cap.
  - Host CA certificates were **not** mounted for `rla` — `rla` relied solely on its embedded `x509roots/fallback` bundle, including inside CA-less images (`sqlite-with-gcov`, `regex-log`).
  - Of 440 runs, 438 completed cleanly: `codex` hit the 30-minute cap once (`tb-ds` `schemelike-metacircular-eval`), and `rla` `v0.6.0` hit a 2-minute streaming HTTP timeout once (`tb-luna` `filter-js-from-html`, fixed in `v0.6.1`, 0 errors across the subsequent 330 runs). `opencode v2.4.3` completed 110 / 110 runs with 0 errors and 0 timeouts.
  - **HTTP `429` retries in `swe-ds`**: `pi` (6 tasks) and `codex` (11 tasks) encountered transient upstream `429` rate limits and recovered via automatic retry (`0` abnormal terminations). Tasks that experienced `429` retries actually passed at **higher** rates than non-429 tasks (`codex`: 4/11 = 36% vs 3/14 = 21%; `pi`: 3/6 = 50% vs 8/19 = 42%) — longer multi-turn solves simply had more chances to hit transient rate limits, and retries did not depress pass rates.
- **Caveats**:
  - Main matrix is single-run (`K=1`); 1–2 task pass-rate differences are within run-to-run variance.
  - Container RAM and CPU averages are 5-second `docker stats` samples of the **entire container** (agent + task build/test subprocesses), not harness-only process memory (for example, `pi`'s `183 MiB` avg in `swe-ds` includes a heavy PyTorch/Transformers test run in `hiyouga__llama-factory-7505`). Pure harness memory is measured separately in [Part 2](#part-2--lightness-benchmark-20-idle-frontends--hello-tokens).

---

## Part 2 — Lightness Benchmark (20 Idle Frontends & "hello" Tokens)

> These are idle/startup figures on one Linux machine, not a fixed ratio across all environments. Active sessions, loaded context, extensions, and tool execution grow memory and token usage for every agent.

### Primary 4-Harness Comparison (Same Versions as Part 1)

Measured **2026-12-31** on the exact same four binaries benchmarked in Part 1, with strictly isolated `HOME` / state directories outside `/home` (verified **0 personal skills** injected into any agent) and uniform **`tiktoken o200k_base`** token counting on a local fake OpenAI-compatible endpoint (`mock-model`):

| Agent (Part 1 versions) | 20 Idle Frontends (PSS) | vs `rla` | "hello" Tokens (`o200k_base`) | vs `rla` | Idle CPU (10s) | Architecture |
| --- | ---: | ---: | ---: | ---: | ---: | --- |
| **`rla`** `v0.6.1` (7 tools) | **300 MiB** (299.8) | **1.0x** | **996** | **1.0x** | **0.0%** | One shared daemon (`24.2 MiB`) + 20 thin frontends (`13–17 MiB` each) |
| **Codex** `0.179.0` (8 tools) | 962 MiB (960.2–963.6) | 3.2x | 7,566 | 7.6x | 2.0% | Shared app-server daemon (`223 MiB` + helper) + 20 frontends (`25–56 MiB` each) |
| **pi** `1.12.0` (4 tools) | 1,624 MiB (1,623.6) | 5.4x | 1,179 | 1.2x | **0.0%** | 20 full Node processes (`78–84 MiB` each), no shared backend |
| **opencode** `v2.4.3` (12 tools) | 2,235 MiB (2,233.1–2,235.9) | 7.5x | 5,941 | 6.0x | 9.1% | Shared background server (`293.5 MiB`) + 20 TUIs (`95–99 MiB` each) |

#### Primary `"hello"` Token Breakdowns (`tiktoken o200k_base`)

- **`rla` `v0.6.1` — 996 tokens** (7 built-in tools enabled): system `243` + tools `752` (`read`, `bash`, `edit`, `write`, `web_fetch`, `web_search`, `browser`) + message `1`.
- **`pi` `1.12.0` — 1,179 tokens** (4 built-in tools): system `569` + tools `609` (`read`, `bash`, `edit`, `write`) + message `1`.
- **`opencode` `v2.4.3` — 5,941 tokens** (12 built-in tools, excluding background title request): system `3,096` + tools `2,844` (`edit`, `glob`, `grep`, `question`, `read`, `shell`, `skill`, `subagent`, `webfetch`, `websearch`, `write`, `execute`) + message `1`.
- **`Codex` `0.179.0` — 7,566 tokens** (8 built-in tools, **0 personal skills**): developer instructions + 4 built-in `.system` skills `3,995` + tools `3,457` (`exec_command`, `write_stdin`, `message_user`, `view_image`, `list_agent_models`, `multi_agent_v1`, `goals`, `web_search`) + environment context & `"hello"` `114`.

### Broader Ecosystem Reference

Measured **2026-12-23 to 2026-12-26** on the same Linux machine using the same 20-PTY methodology and `o200k_base` counting (ratios normalized against `rla` `v0.6.1`'s `300 MiB` and `996` tokens):

| Agent (date measured) | 20 Idle Frontends (PSS) | vs `rla` `v0.6.1` | "hello" Tokens (`o200k_base`) | vs `rla` `v0.6.1` | Idle CPU (10s) | Architecture |
| --- | ---: | ---: | ---: | ---: | ---: | --- |
| **Claude Code** `2.1.318` (12-25) | 2,624 MiB | 8.7x | 18,465 | 18.5x | 3.0% | One full process per window, no shared backend |
| **agy** `1.6.4` (12-26) | 2,464 MiB | 8.2x | not measured | — | ~0.3% (lifetime) | One full process per window (pre-login lower bound) |
| **Crush** `v0.104.0` (12-25) | 727 MiB | 2.4x | 14,981 | 15.0x | 9.6% | Default one full process per window |

### Methodology, Token Breakdowns & Caveats

- **20 Idle Frontends (PSS & Idle CPU)**: 20 interactive TUI frontends launched inside `120x40` PTYs in an empty directory (spaced `0.12s` apart, settled `60s`, sampled and re-sampled `10s` later) with isolated `HOME`/state and a dead/fake local endpoint. Every run's processes (frontends + any detached shared daemon/server) are tracked via a unique environment tag in `/proc/<pid>/environ`, with **PSS** summed from `/proc/<pid>/smaps_rollup` (excluding the terminal emulator) and single-core CPU % measured over the `10s` window (`100%` = one full logical core). All four primary 20-frontend runs (`rla`, `Codex`, `pi`, `opencode`) were verified to reach their main interactive input screen (`Codex` was placed under `/var/tmp` with trusted empty cwd to avoid Codex's `/tmp` helper-path warning and folder-trust modal; `opencode` retained its default update-banner behavior).
- **`"hello"` Capture**: Sent `"hello"` against a local fake OpenAI-compatible HTTP server (`mock-model`) in an empty directory outside `/home` and counted `system/developer + tools + user messages` with `tiktoken` `o200k_base` as a uniform yardstick.
- **Broader ecosystem breakdowns & caveats**:
  - **Claude Code (`2.1.318`) — 18,465**: system `1,738` + tools `14,053` (14 tools) + messages/env `2,674`; API-key mode (`claude-opus-5-5`), deferred tools unloaded.
  - **Crush (`v0.104.0`) — 14,981**: developer prompt `4,923` + tools `9,979` (30 tools) + messages `79` (excluding 131-token title request); default per-window mode.
  - **agy (`1.6.4`) — 2,464 MiB**: unsigned-in pre-login lower bound (`"hello"` not measured because agy has no custom-endpoint/API-key flag).

---

## Archive

- [Lightness benchmark (2026-12-25)](lightness-2026-12-25.md) — original standalone lightness report (`rla` `v0.4.0`)
- [Codex vs rla on Linux](codex-vs-rla-linux.md) — earlier graphical-window, streaming, and PTY comparisons
- [Codex vs rla on Windows](codex-vs-rla-windows.md) — earlier Windows comparison
