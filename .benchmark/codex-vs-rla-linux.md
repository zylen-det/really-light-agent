# Codex vs rla: 20-Terminal Resource Benchmark on Linux

## 2026-12-24: Default-vs-default idle benchmark (20 frontends)

Test date: 2026-12-24  
Environment: Linux, 20 idle frontends, default configuration for both tools (shared daemon for both `rla` and Codex).

Method: Launch 20 idle terminal frontends with default settings (each sharing its respective background daemon), allow 60 seconds to settle, and sum application PSS including the backend daemon process(es).

| Metric | Codex (default shared daemon) | rla (default shared daemon) |
| --- | ---: | ---: |
| Application PSS (incl. backend) | 1,372–1,380 MiB | 371 MiB |

---

## 2026-12-06: Earlier graphical-window and PTY benchmarks

Test date: 2026-12-06  
Environment: Linux, Intel Core i5-14600K (20 logical CPUs), 31 GiB RAM  
Codex version: `codex-cli 0.174.0`

These measurements were taken on one machine. Background load, working directory, startup configuration, and sampling period can affect the results. CPU usage of 100% means one fully utilized logical core. PSS apportions shared memory pages among processes; USS measures private memory; RSS can count shared pages more than once.

## Idle: graphical terminal windows

Each group launched 20 Kitty windows with isolated test state. After approximately 25 seconds of settling, resources were measured over approximately 10 seconds. All 20 windows were checked for a visible input prompt. Codex ran with `--no-daemon`; rla used 20 frontends sharing one daemon, which is included in the application figures. No model requests were sent.

| Metric | Codex | rla |
| --- | ---: | ---: |
| Application PSS | 1,666 MiB | 381 MiB |
| Application USS | 1,537 MiB | 344 MiB |
| Application RSS | 4,182 MiB | 1,124 MiB |
| Application CPU | 16.4% | Approximately 0% |
| PSS of 20 Kitty instances | 1,097 MiB | 1,060 MiB |

In this configuration, rla used approximately 77% less application PSS. This was a single run: memory is a snapshot at the end of sampling, and CPU is the average over the sampling period. The difference should not be treated as a fixed ratio across environments.

## Streaming: graphical terminal windows

Each group launched 20 Kitty windows. Once all main requests arrived, a local mock server streamed the same content to each client concurrently. Each response consisted of 120 text chunks sent at 100 ms intervals, followed by an end marker: 9,627 ASCII characters in total. The main stream lasted approximately 12 seconds. All 20 main requests completed in each group, and all 20 windows displayed the end marker.

| Metric | Codex | rla |
| --- | ---: | ---: |
| Mean application PSS | 1,617 MiB | 469 MiB |
| Sampled peak application PSS | 1,626 MiB | 482 MiB |
| Mean application USS | 1,460 MiB | 431 MiB |
| Mean application CPU | 160% | 107% |
| Mean PSS of 20 Kitty instances | 1,111 MiB | 1,115 MiB |

In this configuration, rla used approximately 71% less mean application PSS and 33% less CPU. Application figures include rla's shared daemon; Kitty is reported separately.

Codex used the Responses API and rla used the Chat Completions API. The response text and pacing matched, but the protocols and implementations differed. Codex also made 20 background title requests, which the mock server answered briefly; the associated application overhead remains in the measurements. CPU sampling included a short period near the end of streaming and may have missed short-lived processes that started and exited between samples. The end marker confirms that the display reached the end of the response; it does not independently verify every preceding character. This test made no real model calls and does not measure model inference speed.

## Separate PTY idle test

A separate agent ran two idle trials per application on the same machine using 20 pseudo-terminals (PTYs). PTYs host interactive TUIs but do not include a graphical terminal emulator. The following figures are averages across the two trials:

| Metric | Codex | rla |
| --- | ---: | ---: |
| Application PSS | Approximately 1,350 MiB | Approximately 681 MiB |
| Application USS | Approximately 1,207 MiB | Approximately 642 MiB |
| Application RSS | Approximately 4,505 MiB | Approximately 2,140 MiB |
| Application CPU | Approximately 61% | Approximately 0% |

In this test, each of the 20 rla frontends used a separate state directory and therefore had its own daemon: **20 daemons** rather than the single shared daemon in the graphical-window test. The script waited 12 seconds after launching, sampled for approximately 8 seconds at roughly 400 ms intervals, and averaged two trials. Its working directory was the project root, and its readiness check required only that each process remained alive and had produced terminal output. The Codex tests also differed in process counts, working directory, and settling time, so the existing data cannot attribute their differences to a single cause.

## Raw data and rerunning

The graphical-window scripts, raw JSON, and test rla executable are stored locally in `~/benchmarks/rla-codex-windows/`. The README in that directory documents dependencies and execution. Rerunning a script overwrites its corresponding JSON file. Since the scripts were moved, they use an empty `work/` directory there, which differs from the original test working directory.

The PTY script is at `/tmp/rla_bench20.py`, and its results are at `/tmp/rla-bench20-results.jsonl`; files in `/tmp` may be removed by the system. For a directly comparable follow-up, use the same terminal type, daemon count, working directory, readiness criteria, settling time, and sampling method, and repeat the trials.
