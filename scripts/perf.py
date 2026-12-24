#!/usr/bin/env python3
"""Repeatable LAM performance measurements. See docs/performance.md."""

import argparse
from concurrent.futures import ThreadPoolExecutor
from contextlib import ExitStack, contextmanager
import hashlib
import json
import math
import os
from pathlib import Path
import platform
import re
import shlex
import shutil
import socket
import statistics
import struct
import subprocess
import sys
import tempfile
import time
from types import SimpleNamespace


ROOT = Path(__file__).resolve().parents[1]
FRAME = struct.Struct("!BI")
COLS, ROWS = 120, 40
READY = b"perf-fixture-ready"
BENCHMARKS = (
    "TermFullRedraw|TermOneRow|TermIdle|TermReopen|TermScroll|TermScrollback|"
    "TermFrameLatency|LayoutSidebar200|SidebarRows200|PaletteMatches200|PaletteTyping200"
)

# The fixture has a fixed workload, disables terminal-driver echo, and
# acknowledges commands only after writing their output to the PTY.
FIXTURE = r"""
import sys
import termios
import time

attrs = termios.tcgetattr(0)
attrs[3] &= ~termios.ECHO
termios.tcsetattr(0, termios.TCSANOW, attrs)
out = sys.stdout.buffer
out.write(b"perf-fixture-ready\n")
out.flush()
for line in sys.stdin.buffer:
    op, token, *args = line.split()
    if op in (b"history", b"stream"):
        for i in range(int(args[0])):
            out.write(b"\x1b[38;5;108m%06d perf-history %s\x1b[0m\n" % (i, b"x" * 80))
            if op == b"stream" and (i + 1) % 32 == 0:
                out.flush()
                time.sleep(0.005)
    out.write(token + b"\n")
    out.flush()
"""


def send_frame(conn, kind, payload=b""):
    conn.sendall(FRAME.pack(kind, len(payload)) + payload)


def read_exact(conn, size, deadline):
    data = bytearray()
    while len(data) < size:
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            raise TimeoutError("timed out reading a LAM frame")
        conn.settimeout(remaining)
        chunk = conn.recv(size - len(data))
        if not chunk:
            raise RuntimeError("LAM closed the connection mid-frame")
        data.extend(chunk)
    return data


def read_frame(conn, deadline):
    kind, length = FRAME.unpack(read_exact(conn, FRAME.size, deadline))
    if length > 16 << 20:
        raise RuntimeError(f"LAM sent an oversized frame ({length} bytes)")
    return kind, read_exact(conn, length, deadline)


def wait_for_text(conn, deadline, marker, prefix=b""):
    if marker in prefix:
        return
    tail = prefix[-len(marker):]
    while True:
        kind, payload = read_frame(conn, deadline)
        if kind in (2, 4):
            if marker in payload or marker in tail + payload[:len(marker)]:
                return
            tail = (tail + payload[-len(marker):])[-len(marker):]


def open_socket(path, timeout):
    conn = socket.socket(socket.AF_UNIX)
    try:
        conn.settimeout(timeout)
        conn.connect(str(path))
    except BaseException:
        conn.close()
        raise
    return conn


@contextmanager
def isolated_server(binary, timeout):
    # Short paths fit the Unix socket limit even when TMPDIR is long.
    with tempfile.TemporaryDirectory(prefix="lam-perf-", dir="/tmp") as tmp:
        root = Path(tmp)
        sockets = root / "s"
        environment = os.environ.copy()
        environment.update({
            "HOME": str(root),  # Only the benchmark child gets an isolated home.
            "XDG_STATE_HOME": str(root / "state"),
            "XDG_CONFIG_HOME": str(root / "config"),
            "XDG_CACHE_HOME": str(root / "cache"),
            "XDG_RUNTIME_DIR": str(root),
            "LAM_SOCKET_DIR": str(sockets),
            "LAM_BIN": str(binary),
            "LAM_SERVER_IDLE": "1h",
            "LAM_KEEP_AWAKE": "0",
            "LAM_UPDATE_CHECK": "0",
        })
        fixture = root / "fixture.py"
        fixture.write_text(FIXTURE, encoding="utf-8")
        start = time.monotonic()
        with (root / "server.log").open("w+b") as log:
            server = subprocess.Popen(
                [binary, "server"], cwd=root, env=environment,
                stdin=subprocess.DEVNULL, stdout=log, stderr=log,
            )
            server_socket = sockets / ".server.sock"
            try:
                deadline = start + timeout
                while True:
                    if server.poll() is not None:
                        log.seek(0)
                        detail = log.read().decode(errors="replace").strip()
                        raise RuntimeError(f"LAM server exited ({server.returncode})\n{detail}")
                    if time.monotonic() >= deadline:
                        raise TimeoutError("LAM server did not become ready")
                    try:
                        conn = open_socket(server_socket, timeout)
                    except (FileNotFoundError, ConnectionRefusedError):
                        time.sleep(0.001)
                        continue
                    with conn:
                        send_frame(conn, 20)  # frameServerHello
                        kind, payload = read_frame(conn, deadline)
                        if kind != 21 or json.loads(payload)["pid"] != server.pid:
                            raise RuntimeError("unexpected hello from the isolated LAM server")
                    break
                yield SimpleNamespace(
                    pid=server.pid, root=root, sockets=sockets, fixture=fixture, environment=environment,
                    started_ms=(time.monotonic() - start) * 1000,
                )
            finally:
                if server.poll() is None:
                    server.terminate()
                    try:
                        server.wait(timeout=8)
                    except subprocess.TimeoutExpired:
                        server.kill()
                        server.wait()


def create_session(sockets, fixture, name, timeout):
    request = json.dumps({
        "name": name,
        "cwd": str(fixture.parent),
        "command": "exec " + shlex.join([sys.executable, str(fixture)]),
        "env": ["PATH=/usr/bin:/bin", "LANG=C"],
    }).encode()
    with open_socket(sockets / ".server.sock", timeout) as conn:
        send_frame(conn, 29, request)  # reqCreate
        kind, response = read_frame(conn, time.monotonic() + timeout)
        if kind != 21:  # answerOK
            raise RuntimeError(f"create {name} failed: {response.decode(errors='replace')}")
    return sockets / ".server.sock", name


@contextmanager
def attach(session, timeout, history=False):
    path, name = session
    start = time.monotonic()
    with open_socket(path, timeout) as conn:
        request = json.dumps({"name": name, "cols": COLS, "rows": ROWS, "history": history}).encode()
        send_frame(conn, 31, request)  # reqAttach
        kind, response = read_frame(conn, start + timeout)
        if kind != 21:  # answerOK
            raise RuntimeError(f"attach {name} failed: {response.decode(errors='replace')}")
        kind, snapshot = read_frame(conn, start + timeout)
        if kind != 4 or not snapshot:
            raise RuntimeError("expected a nonempty terminal snapshot")
        yield conn, snapshot, (time.monotonic() - start) * 1000


def ps_field(pid, field):
    out = subprocess.run(["ps", "-o", field + "=", "-p", str(pid)], capture_output=True, text=True, check=True)
    return out.stdout.strip()


def pss_kib(pid):
    if sys.platform == "darwin":  # no PSS there: the resident size, which counts shared pages whole
        return int(ps_field(pid, "rss"))
    with Path(f"/proc/{pid}/smaps_rollup").open() as rollup:
        for line in rollup:
            if line.startswith("Pss:"):
                return int(line.split()[1])
    raise RuntimeError(f"no PSS reported for PID {pid}")


def cpu_seconds(pid):
    if sys.platform == "darwin":  # [[days-]hours:]minutes:seconds.hundredths
        days, _, clock = ps_field(pid, "time").rpartition("-")
        seconds = 0.0
        for part in clock.split(":"):
            seconds = seconds * 60 + float(part)
        return seconds + 86400 * int(days or 0)
    # Parenthesized comm may contain spaces or parentheses. Following it,
    # indices 11 and 12 are utime and stime in clock ticks.
    fields = Path(f"/proc/{pid}/stat").read_text().rsplit(")", 1)[1].split()
    return (int(fields[11]) + int(fields[12])) / os.sysconf("SC_CLK_TCK")


def idle_sample(pid, seconds):
    memory = [pss_kib(pid)]
    start = time.monotonic()
    cpu_start = cpu_seconds(pid)
    time.sleep(seconds / 2)
    memory.append(pss_kib(pid))
    time.sleep(seconds / 2)
    cpu = cpu_seconds(pid) - cpu_start
    elapsed = time.monotonic() - start
    memory.append(pss_kib(pid))
    return {
        "pss_kib": statistics.median(memory),
        "pss_samples_kib": memory,
        "cpu_ms_per_s": cpu * 1000 / elapsed,
    }


def fixture_request(conn, timeout, operation, token, argument=b""):
    start = time.monotonic()
    conn.settimeout(timeout)
    send_frame(conn, 1, b" ".join((operation, token, argument)).rstrip() + b"\n")
    wait_for_text(conn, start + timeout, token)
    return (time.monotonic() - start) * 1000


def stream_sample(pid, conn, timeout, lines):
    with ThreadPoolExecutor(max_workers=1) as pool:
        pending = pool.submit(
            fixture_request, conn, timeout, b"stream", b"perf-stream-end", str(lines).encode(),
        )
        memory = [pss_kib(pid)]
        while not pending.done():
            time.sleep(0.02)
            memory.append(pss_kib(pid))
        return {
            "elapsed_ms": pending.result(),
            "peak_sampled_pss_kib": max(memory),
            "pss_sample_count": len(memory),
        }


def session_trial(binary, count, args):
    with isolated_server(binary, args.timeout) as run:
        pid, sockets, fixture = run.pid, run.sockets, run.fixture
        prefix = sockets.parent.name
        paths = [create_session(sockets, fixture, f"{prefix}-{i}", args.timeout) for i in range(count)]
        # Set the grid once before comparing attached and detached memory.
        for path in paths:
            with attach(path, args.timeout) as (conn, snapshot, _):
                wait_for_text(conn, time.monotonic() + args.timeout, READY, snapshot)
        time.sleep(args.settle_seconds)
        trial = {"detached": idle_sample(pid, args.idle_seconds)}
        if not paths:
            return trial

        with ExitStack() as stack:
            clients = [
                stack.enter_context(attach(path, args.timeout))[0] for path in paths
            ]
            time.sleep(args.settle_seconds)
            trial["attached"] = idle_sample(pid, args.idle_seconds)
            trial["viewport_attach_ms"] = []
            trial["pty_echo_ms"] = []
            for i in range(args.latency_samples):
                with attach(paths[0], args.timeout) as (_, _, elapsed):
                    trial["viewport_attach_ms"].append(elapsed)
                trial["pty_echo_ms"].append(
                    fixture_request(clients[0], args.timeout, b"echo", f"perf-echo-{i:08d}".encode())
                )
            trial["stream"] = stream_sample(pid, clients[0], args.timeout, args.history_lines)
            for conn in clients[1:]:
                fixture_request(conn, args.timeout, b"history", b"perf-history-end", str(args.history_lines).encode())
            time.sleep(args.settle_seconds)
            trial["history_attached"] = idle_sample(pid, args.idle_seconds)
            trial["history_attach_ms"] = []
            trial["history_bytes"] = []
            for _ in range(args.latency_samples):
                with attach(paths[0], args.timeout, history=True) as (_, snapshot, elapsed):
                    if b"perf-history" not in snapshot:
                        raise RuntimeError("the history attach did not return the fixture history")
                    trial["history_attach_ms"].append(elapsed)
                    trial["history_bytes"].append(len(snapshot))
        time.sleep(args.settle_seconds)
        trial["history_detached"] = idle_sample(pid, args.idle_seconds)
        return trial


def p95(values):
    return sorted(values)[math.ceil(0.95 * len(values)) - 1]


def summarize(startups, trials_by_count):
    summary = {}

    def report_latency(key, values):
        summary[key + ".p50"] = statistics.median(values)
        summary[key + ".p95"] = p95(values)

    report_latency("server_start_ms", startups)
    idle_base = statistics.median(t["detached"]["pss_kib"] for t in trials_by_count[0])
    for count, trials in trials_by_count.items():
        prefix = f"sessions.{count}."
        for phase in ("detached", "attached", "history_attached", "history_detached"):
            if phase not in trials[0]:
                continue
            for metric in ("pss_kib", "cpu_ms_per_s"):
                summary[prefix + phase + "." + metric] = statistics.median(
                    trial[phase][metric] for trial in trials
                )
            if count:
                summary[prefix + phase + ".incremental_pss_kib_per_session"] = (
                    summary[prefix + phase + ".pss_kib"] - idle_base
                ) / count
        if not count:
            continue
        for metric in ("viewport_attach_ms", "pty_echo_ms", "history_attach_ms"):
            report_latency(prefix + metric, [sample for trial in trials for sample in trial[metric]])
        summary[prefix + "history_bytes.p50"] = statistics.median(
            size for trial in trials for size in trial["history_bytes"]
        )
        for metric in ("elapsed_ms", "peak_sampled_pss_kib"):
            summary[prefix + "stream." + metric] = statistics.median(trial["stream"][metric] for trial in trials)
    return summary


def run_server(args):
    if sys.platform != "linux":
        raise RuntimeError("server measurements need Linux /proc")
    binary = args.binary.resolve(strict=True)
    if not binary.is_file() or not os.access(binary, os.X_OK):
        raise RuntimeError(f"{binary} is not executable")
    workloads = {
        "counts": args.counts, "trials": args.trials, "startup_samples": args.startup_samples,
        "latency_samples": args.latency_samples, "history_lines": args.history_lines,
        "idle_seconds": args.idle_seconds, "settle_seconds": args.settle_seconds,
        "grid": [COLS, ROWS],
    }
    with binary.open("rb") as file:
        digest = hashlib.file_digest(file, "sha256").hexdigest()
    startups = []
    for _ in range(args.startup_samples):
        with isolated_server(binary, args.timeout) as run:
            startups.append(run.started_ms)
    trials = {count: [] for count in args.counts}
    for i in range(args.trials):
        for count in args.counts:
            print(f"Trial {i + 1}/{args.trials} with {count} sessions", file=sys.stderr, flush=True)
            trials[count].append(session_trial(binary, count, args))
    result = {
        "schema": 1,
        "binary": str(binary),
        "binary_sha256": digest,
        "platform": platform.platform(),
        "workload": workloads,
        "server_start_ms": startups,
        "trials_by_count": trials,
        "summary": summarize(startups, trials),
    }
    args.output.write_text(json.dumps(result, indent=2) + "\n", encoding="utf-8")


def run_render(args):
    worktree = args.worktree.resolve(strict=True)
    environment = os.environ.copy()
    libghostty = environment.get("LIBGHOSTTY", str(Path.home() / ".cache/lam/libghostty"))
    environment["PKG_CONFIG_PATH"] = os.pathsep.join(filter(None, [
        str(Path(libghostty).expanduser() / "share/pkgconfig"),
        environment.get("PKG_CONFIG_PATH"),
    ]))
    # Use the same frame timing code even if the baseline checkout predates it.
    driver = Path("internal/app/gui_frame_bench_test.go")
    with tempfile.TemporaryDirectory(prefix="lam-bench-") as tmp:
        overlay = Path(tmp) / "overlay.json"
        overlay.write_text(json.dumps({"Replace": {str(worktree / driver): str(ROOT / driver)}}))
        command = [
            "go", "test", "-overlay", str(overlay), "-tags", args.tags, "-run", "^$",
            "-bench", f"^Benchmark({BENCHMARKS})$", "-benchmem", "-count", str(args.count),
            "-benchtime", args.benchtime, "./internal/app",
        ]
        with args.output.open("w", encoding="utf-8") as output:
            subprocess.run(command, cwd=worktree, env=environment, stdout=output, check=True)


def compare(args):
    before = json.loads(args.baseline.read_text(encoding="utf-8"))
    after = json.loads(args.candidate.read_text(encoding="utf-8"))
    for key in ("schema", "platform", "workload"):
        if before[key] != after[key]:
            raise RuntimeError(f"reports differ in {key}, so their measurements are not comparable")
    if before["summary"].keys() != after["summary"].keys():
        raise RuntimeError("reports contain different metrics")
    print(f"{'Metric':<68} {'Baseline':>12} {'Candidate':>12} {'Change':>10}")
    for key, old in before["summary"].items():
        new = after["summary"][key]
        change = f"{(new - old) / abs(old):+.1%}" if old else "n/a"
        print(f"{key:<68} {old:12.3f} {new:12.3f} {change:>10}")


# --- The suite: `perf.py bench` ---


def command_ms(command, environment, samples):
    times = []
    for _ in range(samples):
        start = time.monotonic()
        subprocess.run(command, env=environment, stdin=subprocess.DEVNULL, capture_output=True, check=True, timeout=20)
        times.append((time.monotonic() - start) * 1000)
    return statistics.median(times)


def bench_commands(binary, args):
    """What a shell command costs, and how big the executables are."""
    result = {}
    for file in (binary, args.window_binary):
        if file.exists():
            result[f"size.{file.name}.mib"] = file.stat().st_size / (1 << 20)
    with isolated_server(binary, args.timeout) as run:
        for i in range(5):
            create_session(run.sockets, run.fixture, f"cli-{i}", args.timeout)
        result["cli.version_ms"] = command_ms([binary, "--version"], run.environment, args.samples)
        result["cli.ls_ms"] = command_ms([binary, "ls"], run.environment, args.samples)
    return result


def bench_server(binary, args):
    startups = []
    for _ in range(args.samples):
        with isolated_server(binary, args.timeout) as run:
            startups.append(run.started_ms)
    options = argparse.Namespace(
        timeout=args.timeout, settle_seconds=0.5, idle_seconds=args.idle_seconds,
        latency_samples=args.samples, history_lines=3000,
    )
    return summarize(startups, {n: [session_trial(binary, n, options)] for n in (0, 1, 5)})


def hello_pid(sockets, timeout):
    with open_socket(sockets / ".server.sock", timeout) as conn:
        send_frame(conn, 20)
        kind, payload = read_frame(conn, time.monotonic() + timeout)
        if kind != 21:
            raise RuntimeError("the server did not say hello")
        return json.loads(payload)["pid"]


def bench_handover(binary, args):
    """An update: a newer lam takes over a server with five sessions. The
    pause is how long an open pane is without its session."""
    totals, pauses = [], []
    for _ in range(max(2, args.samples // 3)):
        with isolated_server(binary, args.timeout) as run:
            sessions = [create_session(run.sockets, run.fixture, f"move-{i}", args.timeout) for i in range(5)]
            newer = run.root / "lam-newer"
            shutil.copyfile(binary, newer)
            newer.chmod(0o755)
            with attach(sessions[0], args.timeout) as (conn, snapshot, _):
                wait_for_text(conn, time.monotonic() + args.timeout, READY, snapshot)
                fixture_request(conn, args.timeout, b"history", b"perf-history-end", b"3000")
                start = time.monotonic()
                process = subprocess.Popen(
                    [newer, "server", "--takeover"], cwd=run.root, env=run.environment | {"LAM_BIN": str(newer)},
                    stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                )
                try:
                    try:
                        while True:
                            read_frame(conn, start + args.timeout)
                    except (RuntimeError, ConnectionError):
                        gone = time.monotonic()
                    conn.close()  # as a pane does; the old server waits for it
                    while True:
                        try:
                            with attach(sessions[0], args.timeout) as (_, again, _):
                                break
                        except (OSError, RuntimeError):
                            if time.monotonic() > start + args.timeout:
                                raise
                            time.sleep(0.001)
                    back = time.monotonic()
                    if hello_pid(run.sockets, args.timeout) != process.pid:
                        raise RuntimeError("the newer server did not take the sessions over")
                    totals.append((back - start) * 1000)
                    pauses.append((back - gone) * 1000)
                finally:
                    process.terminate()
                    try:
                        process.wait(timeout=8)
                    except subprocess.TimeoutExpired:
                        process.kill()
                        process.wait()
    return {"handover.total_ms": statistics.median(totals), "handover.pane_pause_ms": statistics.median(pauses)}


def display_environment():
    """How to reach the desktop from the isolated home, or None without one."""
    if sys.platform == "darwin":
        return {}
    found = {}
    if name := os.environ.get("WAYLAND_DISPLAY"):
        found["WAYLAND_DISPLAY"] = str(Path(os.environ.get("XDG_RUNTIME_DIR", "/")) / name)
    if name := os.environ.get("DISPLAY"):
        found["DISPLAY"] = name
        found["XAUTHORITY"] = os.environ.get("XAUTHORITY", str(Path.home() / ".Xauthority"))
    return found or None


@contextmanager
def open_window(run, binary, display, timeout):
    """The window on run's sessions, once it shows a terminal. The trace it
    wrote (internal/app/gui_trace.go) is whole after the window has closed."""
    path = run.root / "trace.json"
    path.unlink(missing_ok=True)
    window = SimpleNamespace(trace=None)
    with (run.root / "window.log").open("w+b") as log:
        window.start = time.time_ns()
        process = subprocess.Popen(
            [binary, "gui"], cwd=run.root,
            env=run.environment | display | {"LAM_BIN": str(run.binary), "LAM_GUI_TRACE": str(path)},
            stdin=subprocess.DEVNULL, stdout=log, stderr=log,
        )
        window.pid = process.pid
        try:
            deadline = time.monotonic() + timeout
            while not path.exists():
                if process.poll() is not None or time.monotonic() > deadline:
                    log.seek(0)
                    detail = log.read().decode(errors="replace").strip()
                    raise RuntimeError(f"the window showed no terminal within {timeout:g} s\n{detail}")
                time.sleep(0.005)
            yield window
            process.terminate()  # closes it the normal way
            process.wait(timeout=8)
            window.trace = json.loads(path.read_text())
        finally:
            if process.poll() is None:
                process.kill()
                process.wait()


def bench_window(binary, args):
    """The real window, on this desktop: it opens and closes several times."""
    display = display_environment()
    if display is None:
        print("  no desktop here: the window is not measured", file=sys.stderr)
        return {}
    if not args.window_binary.exists():
        print(f"  no {args.window_binary}: run `make gui`", file=sys.stderr)
        return {}
    result = {}
    marks = {"ready": [], "first_frame": [], "terminal": []}

    def since_start(window, mark):
        return (window.trace[mark] - window.start) / 1e6

    for count in (1, 5):
        with isolated_server(binary, args.timeout) as run:
            run.binary = binary
            sessions = [create_session(run.sockets, run.fixture, f"shell-{i}", args.timeout) for i in range(count)]
            state = run.root / "state" / "lam"
            state.mkdir(parents=True, exist_ok=True)
            (state / "last-session").write_text("shell-0\n")
            for session in sessions:
                with attach(session, args.timeout) as (conn, snapshot, _):
                    wait_for_text(conn, time.monotonic() + args.timeout, READY, snapshot)
            if count == 1:
                with open_window(run, args.window_binary, display, args.timeout) as window:
                    pass
                result["window.first_start.terminal_ms"] = since_start(window, "terminal")
                for _ in range(max(3, args.samples // 2)):
                    with open_window(run, args.window_binary, display, args.timeout) as window:
                        pass
                    for mark, values in marks.items():
                        values.append(since_start(window, mark))
                for mark, values in marks.items():
                    result[f"window.start.{mark}_ms"] = statistics.median(values)
            with open_window(run, args.window_binary, display, args.timeout) as window:
                # Ten seconds in it asks the system about fonts again: --full waits
                # that out, and a short run is over before it.
                time.sleep(args.window_settle_seconds)
                idle_start = time.time_ns()
                idle = idle_sample(window.pid, args.idle_seconds)
                idle_end = time.time_ns()
                if count == 1:
                    with attach(sessions[0], args.timeout) as (conn, _, _):
                        cpu, begun = cpu_seconds(window.pid), time.time_ns()
                        stream_sample(window.pid, conn, args.timeout, 6000)
                        time.sleep(0.1)
                        cpu, ended = cpu_seconds(window.pid) - cpu, time.time_ns()
            prefix = f"window.sessions.{count}."
            frames = window.trace["frames"]
            result[prefix + "memory_mib"] = idle["pss_kib"] / 1024
            result[prefix + "idle_cpu_ms_per_s"] = idle["cpu_ms_per_s"]
            result[prefix + "idle_frames_per_s"] = (
                sum(idle_start <= f["at"] <= idle_end for f in frames) * 1e9 / (idle_end - idle_start)
            )
            if count == 1:
                seconds = (ended - begun) / 1e9
                during = [f["ns"] / 1e6 for f in frames if begun <= f["at"] <= ended]
                if not during:
                    raise RuntimeError("the window drew nothing while its session printed")
                result["window.output.cpu_ms_per_s"] = cpu * 1000 / seconds
                result["window.output.frames_per_s"] = len(during) / seconds
                result["window.output.frame_ms.p50"] = statistics.median(during)
                result["window.output.frame_ms.p95"] = p95(during)
    return result


def bench_code(_, args):
    """The Go benchmarks: one operation's time and memory, the least of five
    runs, which other work on the machine disturbs least."""
    environment = os.environ.copy()
    libghostty = environment.get("LIBGHOSTTY", str(Path.home() / ".cache/lam/libghostty"))
    environment["PKG_CONFIG_PATH"] = os.pathsep.join(filter(None, [
        str(Path(libghostty).expanduser() / "share/pkgconfig"), environment.get("PKG_CONFIG_PATH"),
    ]))
    done = subprocess.run(
        ["go", "test", "-tags", args.tags, "-run", "^$", "-bench", ".", "-benchmem", "-count", "5",
         "-benchtime", args.benchtime, "./internal/app"],
        cwd=ROOT, env=environment, capture_output=True, text=True,
    )
    if done.returncode:
        raise RuntimeError("the Go benchmarks failed:\n" + (done.stdout + done.stderr)[-3000:])
    samples = {}
    for line in done.stdout.splitlines():
        if not (match := re.match(r"Benchmark(\S+?)(?:-\d+)?\s+\d+\s+(.*)", line)):
            continue
        numbers = match[2].split()
        for value, unit in zip(numbers[::2], numbers[1::2]):
            if unit in ("ns/op", "B/op"):
                samples.setdefault(f"code.{match[1]}.{unit}", []).append(float(value))
    if not samples:
        raise RuntimeError("no Go benchmark ran")
    return {name: min(values) for name, values in samples.items()}


PARTS = {
    "commands": bench_commands, "server": bench_server, "handover": bench_handover,
    "window": bench_window, "code": bench_code,
}
# Differences this small are noise, whatever the percentage says.
NOISE = {"_ms": 1.0, "_ms.p50": 0.5, "_ms.p95": 1.0, "cpu_ms_per_s": 3.0, "_kib": 512, "_per_session": 512,
         "_mib": 1.0, "ns/op": 50, "B/op": 64, "frames_per_s": 2.0}
MORE_IS_BETTER = ("output.frames_per_s",)


def verdict(name, old, new):
    # Sizes repeat well, times less so.
    threshold = 0.10 if name.endswith(("kib", "mib", "_per_session", "B/op")) else 0.25
    noise = max((v for suffix, v in NOISE.items() if name.endswith(suffix)), default=0)
    if abs(new - old) <= noise or not old or abs(new - old) / abs(old) < threshold:
        return ""
    return "better" if (new < old) != name.endswith(MORE_IS_BETTER) else "WORSE"


def print_report(report, before):
    print(f"\n{'Metric':<62} {'Before' if before else '':>12} {'Now':>12}")
    part = ""
    for name, new in report["summary"].items():
        if name.split(".")[0] != part:
            part = name.split(".")[0]
            print(f"\n{part}")
        old = before["summary"].get(name) if before else None
        line = f"  {name:<60} {'' if old is None else f'{old:,.2f}':>12} {new:12,.2f}"
        if old:
            line += f" {(new - old) / abs(old):+8.1%} {verdict(name, old, new)}"
        print(line.rstrip())


def run_bench(args):
    binary = args.binary.resolve(strict=True)
    args.window_binary = args.window_binary.resolve()
    args.samples = 20 if args.full else 9
    args.idle_seconds = 10.0 if args.full else 2.0
    args.window_settle_seconds = 25.0 if args.full else 1.5
    args.benchtime = "1s" if args.full else "0.1s"
    parts = args.only or list(PARTS)
    summary = {}
    for part in parts:
        print(f"Measuring: {part}", file=sys.stderr, flush=True)
        summary |= PARTS[part](binary, args)
    git = subprocess.run(["git", "describe", "--tags", "--always", "--dirty"], cwd=ROOT, capture_output=True, text=True)
    report = {
        "schema": 1, "revision": git.stdout.strip(), "time": time.strftime("%Y-%m-%d %H:%M:%S"),
        "platform": platform.platform(), "full": args.full, "summary": summary,
    }
    args.results.mkdir(parents=True, exist_ok=True)
    before = None
    if args.against:
        before = json.loads(args.against.read_text(encoding="utf-8"))
    else:
        for path in sorted(args.results.glob("*.json"), reverse=True):
            earlier = json.loads(path.read_text(encoding="utf-8"))
            if (earlier["full"], earlier["platform"]) == (report["full"], report["platform"]) and (
                earlier["summary"].keys() & summary.keys()
            ):
                before = earlier
                break
    output = args.results / f"{time.strftime('%Y%m%d-%H%M%S')}-{report['revision'].replace('/', '_')}.json"
    output.write_text(json.dumps(report, indent=2) + "\n", encoding="utf-8")
    print_report(report, before)
    if before:
        print(f"\nBefore: {before['revision']}, {before['time']}")
    print(f"Saved: {output}")


def positive_int(value):
    number = int(value)
    if number < 1:
        raise argparse.ArgumentTypeError("must be at least 1")
    return number


def positive_seconds(value):
    number = float(value)
    if not math.isfinite(number) or number <= 0:
        raise argparse.ArgumentTypeError("must be a positive number of seconds")
    return number


def session_counts(value):
    counts = sorted(set(map(int, value.split(","))))
    if counts[0] != 0:
        raise argparse.ArgumentTypeError("include 0 as the empty-server baseline")
    return counts


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)

    render = commands.add_parser("render", help="run the Go renderer and sidebar benchmarks")
    render.add_argument("--worktree", type=Path, default=ROOT)
    render.add_argument("--tags", default="gui")
    render.add_argument("--count", type=positive_int, default=10)
    render.add_argument("--benchtime", default="1s")
    render.add_argument("--output", type=Path, required=True)
    render.set_defaults(run=run_render)

    server = commands.add_parser("server", help="measure an isolated Linux LAM server")
    server.add_argument("--binary", type=Path, default=ROOT / "lam")
    server.add_argument("--counts", type=session_counts, default=session_counts("0,1,5,20"))
    server.add_argument("--trials", type=positive_int, default=3)
    server.add_argument("--startup-samples", type=positive_int, default=20)
    server.add_argument("--latency-samples", type=positive_int, default=30)
    server.add_argument("--history-lines", type=positive_int, default=3000)
    server.add_argument("--idle-seconds", type=positive_seconds, default=5.0)
    server.add_argument("--settle-seconds", type=positive_seconds, default=3.0)
    server.add_argument("--timeout", type=positive_seconds, default=15.0)
    server.add_argument("--output", type=Path, required=True)
    server.set_defaults(run=run_server)

    bench = commands.add_parser("bench", help="measure everything briefly and compare it with the last time")
    bench.add_argument("--binary", type=Path, default=ROOT / "lam")
    bench.add_argument("--window-binary", type=Path, default=ROOT / "lam-gui")
    bench.add_argument("--only", action="append", choices=PARTS, help="one part; may be given again")
    bench.add_argument("--full", action="store_true", help="more samples and longer idle times")
    bench.add_argument("--against", type=Path, help="a saved report to compare with, not the last one")
    bench.add_argument("--results", type=Path, default=Path.home() / ".cache/lam/bench")
    bench.add_argument("--tags", default="gui")
    bench.add_argument("--timeout", type=positive_seconds, default=20.0)
    bench.set_defaults(run=run_bench)

    diff = commands.add_parser("compare", help="compare two JSON server reports")
    diff.add_argument("baseline", type=Path)
    diff.add_argument("candidate", type=Path)
    diff.set_defaults(run=compare)

    args = parser.parse_args()
    try:
        args.run(args)
    except (OSError, RuntimeError, ValueError, subprocess.CalledProcessError) as error:
        parser.exit(1, f"perf: {error}\n")


if __name__ == "__main__":
    main()
