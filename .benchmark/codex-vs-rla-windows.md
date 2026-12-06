# Codex vs RLA: Windows Benchmark Results

RLA v0.1.0 and Codex CLI 0.174.0, with 10 clients per application. Memory and CPU figures are totals for each group, including agent background processes.

| Metric | RLA v0.1.0 | Codex 0.174.0 |
| --- | ---: | ---: |
| Clients reaching input screen | 10 / 10 | 10 / 10 |
| Median first screen | 0.441 s | 0.243 s |
| Median input screen ready | 0.441 s | 1.607 s |
| P95 input screen ready | 0.483 s | 1.906 s |
| Mean working set (RSS) | 411.9 MiB | 1,109.1 MiB |
| Mean private committed memory | 693.0 MiB | 428.9 MiB |
| Peak private committed memory | 693.4 MiB | 469.4 MiB |
| Idle CPU (whole machine) | 1.350% | 0.087% |
| Idle CPU (single-core equivalent) | 21.608% | 1.393% |
| CPU time during sampling | 12.844 s | 0.828 s |
| Persistent agent processes | 11 | 10 |
