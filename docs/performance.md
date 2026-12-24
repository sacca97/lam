# Performance harness

## Everything at once

```sh
make bench                  # about a minute
make bench BENCH=--full     # several minutes: more samples, longer idle times
python3 scripts/perf.py bench --only window --only handover
```

It builds `lam` and `lam-gui`, measures them, and prints each number beside the last run's on this machine, marking those clearly better or worse (10% for sizes, 25% for times). Every run is saved in `~/.cache/lam/bench`; `--against FILE` compares with one of those in place of the last. Sessions run in a temporary home, so yours are not touched. Leave the machine alone meanwhile, and measure twice before believing a change in time.

| Part | What it measures |
| --- | --- |
| `commands` | Executable sizes, and what `lam --version` and `lam ls` take |
| `server` | Server start, memory and idle CPU with 0, 1 and 5 sessions, attach and echo times (as below) |
| `handover` | An update with five sessions running: the whole takeover, and how long an open pane is without its session |
| `window` | The real window, which opens and closes a few times: from launch to its first frame and to a terminal shown, memory, idle CPU and frames, and CPU and frame times while a session prints |
| `code` | Every Go benchmark, among them whole-window, settings and file preview frames; the fastest of five runs |

`window.first_start` has no caches of its own yet; `window.start` is every later start. A frame's time runs from the start of its layout until it is handed to the display, so it includes waiting for the GPU. Without a desktop (`WAYLAND_DISPLAY` or `DISPLAY`) the window is skipped. On macOS memory is the resident size, not PSS: compare it only with other macOS runs.

The window writes its times to the file `LAM_GUI_TRACE` names (`internal/app/gui_trace.go`).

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

The server run starts a fresh process for each trial and session count. It uses a temporary home, state directory, and socket directory, and shuts the process down after measurement. It measures the server role in isolation. The fixture processes, benchmark clients, and GUI are outside its PSS totals. Display-level input-to-pixel latency, and SSH and Android performance require separate measurements.

Keep the machine, build flags, benchmark options, and surrounding load fixed. Compare reports with identical settings and inspect their raw samples before treating small changes as improvements. Use `--startup-samples 50 --latency-samples 50` for a more stable p95 estimate. The comparison prints relative changes and leaves interpretation to the reader.
