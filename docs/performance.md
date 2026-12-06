# Performance harness

`scripts/perf.py` runs the renderer and sidebar benchmarks and measures an isolated Linux session server. It needs Python 3.11 or later. The renderer benchmarks also need the repository’s Go and GUI build dependencies, including libghostty. The server measurements need a built LAM executable and Linux `/proc` access.

## Capture a baseline and candidate

Build both revisions with the same Go version, libghostty, and build flags. The example uses two existing checkouts and keeps measurement outputs outside them.

```sh
make -C /path/to/baseline build
make -C /path/to/candidate build

python3 scripts/perf.py render --worktree /path/to/baseline --output /tmp/lam-baseline-go.txt
python3 scripts/perf.py render --worktree /path/to/candidate --output /tmp/lam-candidate-go.txt
benchstat /tmp/lam-baseline-go.txt /tmp/lam-candidate-go.txt

python3 scripts/perf.py server --binary /path/to/baseline/lam --output /tmp/lam-baseline.json
python3 scripts/perf.py server --binary /path/to/candidate/lam --output /tmp/lam-candidate.json
python3 scripts/perf.py compare /tmp/lam-baseline.json /tmp/lam-candidate.json
```

`benchstat` is optional and reads the standard Go benchmark output. `render` uses `-tags gui` by default. Set `--tags gui,nox11` on a Wayland build without X11 development libraries. Set `LIBGHOSTTY` if libghostty is installed outside `~/.cache/lam/libghostty`. The harness uses a Go build overlay to run the same frame timing benchmark in both checkouts. Both revisions need compatible terminal benchmark fixtures.

The default server run takes several minutes. This shorter run checks that the harness works on the machine.

```sh
python3 scripts/perf.py server --binary ./lam --counts 0,1 --trials 1 \
  --startup-samples 3 --latency-samples 3 --history-lines 300 \
  --idle-seconds 0.25 --settle-seconds 0.15 --output /tmp/lam-smoke.json
```

## What the results mean

| Metric | Measurement |
| --- | --- |
| Renderer and sidebar | Full redraw, one-row update, idle layout, output scrolling, scrollback, and 200-session sidebar benchmarks. The output includes `ns/op`, `B/op`, and `allocs/op`. `BenchmarkTermFrameLatency` also reports p50 and p95 CPU-side frame times from up to 1,024 recent frames in each run, with output feeding and viewport movement outside the per-frame timer. Layout runs without a desktop compositor. |
| Server startup | Monotonic time from spawning a fresh server to receiving its socket hello. The executable and libraries may be in the OS page cache. |
| Server PSS | Median of three `smaps_rollup` samples during each idle phase. The default counts are 0, 1, 5, and 20 sessions. Each positive count measures attached and detached sessions with and without a populated scrollback. PSS covers the LAM server, including its native allocations. |
| Incremental PSS per session | For each phase and count, subtract the empty server’s median PSS and divide by the session count. Keep the totals alongside this estimate because allocations may grow in steps. |
| Idle CPU | Server user and system CPU time per second of elapsed idle time. **1000 ms/s** is one fully busy CPU core. Use `--idle-seconds 60` for finer resolution when comparing small differences in idle CPU. |
| Attach and PTY echo | p50 and p95 time to receive a complete viewport or history snapshot, and time for a fixture to acknowledge input through its PTY. The fixed grid is 120×40. The JSON retains individual timings and history payload sizes. |
| Output burst | Server PSS sampled during one paced stream of styled lines, with samples about 20 ms apart. The reported peak is a sampled maximum. Stream duration includes intentional pacing. |

The server run starts a fresh process for each trial and session count. It uses a temporary home, state directory, and socket directory, and shuts the process down after measurement. It measures the server role in isolation. The fixture processes, benchmark clients, and GUI are outside its PSS totals. Desktop startup to first painted frame, display-level input-to-pixel latency, and SSH and Android performance require separate measurements.

Keep the machine, build flags, benchmark options, and surrounding load fixed. Compare reports with identical settings and inspect their raw samples before treating small changes as improvements. Use `--startup-samples 50 --latency-samples 50` for a more stable p95 estimate. The comparison prints relative changes and leaves interpretation to the reader.
