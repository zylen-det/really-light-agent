# Codex vs RLA: Windows Startup and Idle Resource Benchmark

This test compares the **RLA v0.1.0 GitHub Release Windows executable** with Codex CLI 0.174.0. Twenty visible PowerShell windows were opened, with 10 instances of each application. The instances were started concurrently, and idle resources were measured after they became ready.

In this run, RLA reached its input screen sooner and had a smaller working set. Codex displayed its first screen sooner and used less private committed memory and idle CPU. No single memory metric alone establishes overall resource use.

## Test environment and versions

| Item | Configuration |
| --- | --- |
| Test date | 2026-12-06, Asia/Shanghai |
| Run ID | `20261206-133216` |
| Operating system | Windows, version string `Windows-10-10.0.26300-SP0` |
| Logical CPUs | 16 |
| System memory | Approximately 15.7 GiB |
| PowerShell windows | 20 total: 10 RLA and 10 Codex |
| RLA | [v0.1.0 Release](https://github.com/zylen-det/really-light-agent/releases/tag/v0.1.0) |
| Release asset | `rla-windows-amd64.exe`, downloaded and run as `rla.exe` without modifying its contents |
| RLA source commit | `dab25c062d98bc38d9a83be5ffe414e61cc25815` |
| Codex | `codex-cli 0.174.0` |
| Model configuration | `gpt-6.1-sol`, reasoning `medium`; no inference requests were sent |

The release executable's SHA256 was verified against the official `SHA256SUMS.txt`:

```text
871b080f0fa2d674051c171aea8a3aa1ee391dd47be0a7f39148ad65275083bd
```

This report uses the release retest, rather than results from an earlier locally built main branch.

## Method

1. Create isolated configuration and state directories using a copy of local login credentials and an existing model catalog cache.
2. Run the interactive TUIs in 20 PowerShell windows through the same Python/ConPTY wrapper, each with a terminal size of 110 × 32.
3. Release the instances with a common start signal and measure from agent startup; exclude the time needed to create PowerShell and Python wrapper processes.
4. After all instances reach their input screens, wait approximately 10 seconds for settling, then sample idle resources for approximately 60 seconds.
5. Use `psutil` to collect memory and cumulative CPU time, categorizing processes as agents, PowerShell, measurement wrappers, or terminal hosts.
6. Close the windows and background processes created by the test, and remove the copies of login credentials from the test directory.

The sampling loop was configured for a 0.5-second interval, plus process enumeration and measurement overhead. The idle loop ran for 60.013 seconds and collected 101 samples. The first and last samples were 59.440 seconds apart; CPU percentages use that interval.

### Application configurations

- The 10 RLA clients shared one state directory and one daemon; 11 agent processes remained active during the idle period.
- Codex retained the default backend startup behavior for its isolated configuration. An in-process backend was observed in this run, with 10 agent processes remaining active during the idle period. Other existing Codex sessions were excluded.
- Codex explicitly disabled `plugins`, `remote_plugin`, and `apps` to prevent account plugin synchronization from affecting the comparison.
- Codex used `read-only` mode to avoid the first-time sandbox installation dialog; RLA retained its default `ask` permission mode. The test ran no model tasks or tool calls.

### Startup readiness criteria

| Metric | RLA | Codex |
| --- | --- | --- |
| First screen | Terminal output contains `New conversation` | Terminal output contains `OpenAI Codex` |
| Input screen ready | The `ctrl+k` command hint appears | The terminal reports `state=idle:app=codex` |

These are observable screen states and do not guarantee that all background initialization has finished. The two applications use different readiness signals, so the values do not measure precisely equivalent internal initialization work.

## Results

Memory and CPU figures below are **totals for each group of 10 clients and their background processes**, excluding PowerShell, measurement wrappers, and terminal hosts. Memory figures are means during idle sampling unless identified as peaks.

| Metric | RLA v0.1.0 Release | Codex 0.174.0 |
| --- | ---: | ---: |
| Successfully reached input screen | 10 / 10 | 10 / 10 |
| Median first screen | 0.441 s | **0.243 s** |
| Median input screen ready | **0.441 s** | 1.607 s |
| P95 input screen ready | **0.483 s** | 1.906 s |
| Total working set (RSS) | **411.9 MiB** | 1,109.1 MiB |
| Total private committed memory | 693.0 MiB | **428.9 MiB** |
| Peak total private committed memory | 693.4 MiB | **469.4 MiB** |
| Idle CPU (whole-machine percentage) | 1.350% | **0.087%** |
| Idle CPU (single-core-equivalent percentage) | 21.608% | **1.393%** |
| CPU time between first and last samples | 12.844 s | **0.828 s** |
| Persistent agent processes | 11 | 10 |

The ratio of median input-screen readiness times in this run was Codex ÷ RLA ≈ 3.64. This does not mean RLA completes programming tasks or model inference 3.64 times faster. P95 uses the nearest-rank method; with only 10 startup samples per group, the reported P95 equals each group's maximum.

### Separately measured environment overhead

The following figures are excluded from the agent memory totals above.

| Category: mean private committed memory | RLA group | Codex group |
| --- | ---: | ---: |
| 10 PowerShell processes | 528.5 MiB | 526.3 MiB |
| Measurement wrapper processes, including Python | 102.9 MiB | 104.8 MiB |
| Tracked terminal host processes | 38.6 MiB | 38.0 MiB |

Resources used by shared hosts such as Windows Terminal were not fully apportioned between groups, so these figures do not represent the full incremental cost of the desktop environment.

## Interpretation and limitations

- **Working set and private commit measure different things.** Working set counts pages resident in physical memory, and summing it can count shared pages more than once. Private commit uses Windows `PrivateUsage` and does not equal resident RAM. RLA had a smaller working set but higher private commit in this run.
- **CPU uses differences in cumulative process time.** The test sums changes in `user + system` CPU seconds for agent processes and divides by the interval between the first and last samples to obtain the single-core-equivalent percentage. Dividing again by 16 logical CPUs gives the whole-machine percentage.
- **This was one concurrent startup test with warm caches.** It does not describe cold boot, first installation, or the distribution across repeated tests. Each group had 10 clients; the results cannot be directly extrapolated to 20 instances of either agent.
- **One Codex model-cache read error occurred during startup.** The recorded error was `EOF while parsing a value at line 1 column 0`. All clients still reached their input screens and none exited early during sampling. Startup timings include the effect of this event; see the startup error record in the original benchmark artifacts.
- **Workload performance was not tested.** No model requests were sent, so the results do not establish generation speed, tool execution efficiency, code quality, accuracy, or token cost.
- **Results apply to this configuration.** Disabled plugins, isolated configuration directories, permission modes, and the ConPTY wrapper may differ from everyday use.

## Raw records and rerunning

The original report referenced the following artifacts relative to its Windows benchmark working directory. **They were not included with the source document and are not present in this repository**, so the paths below are retained as references rather than working links:

- `results/20261206-133216/report.html` — HTML report
- `results/20261206-133216/summary.csv` and `summary.json` — summaries
- `results/20261206-133216/samples.csv` — raw samples
- `results/20261206-133216/metadata.json` — versions, environment, and process records
- `results/20261206-133216/startup-errors.json` — startup errors
- `bin/releases/v0.1.0/release-info.json` — release download and verification information
- `run_benchmark.py`, `bench_worker.py`, and `analyze_benchmark.py` — benchmark, TUI wrapper, and report generation scripts

In the original working directory, with its dependencies and verified executable, the following PowerShell commands were provided for rerunning. The first opens 20 visible windows and closes them automatically afterward:

```powershell
python run_benchmark.py --release-info bin/releases/v0.1.0/release-info.json
python analyze_benchmark.py
```

The original scripts use a local Codex executable path. Running them on another machine requires adjusting that path and the executable location in the release information, and preparing `psutil`, `pywinpty` in `.bench-deps`, Codex login credentials, and a model catalog cache.
