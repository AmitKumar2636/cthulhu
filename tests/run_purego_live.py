#!/usr/bin/env python3
# SPDX-License-Identifier: GPL-3.0-or-later
"""Run live native AT-SPI Go tests in a disposable private Xvfb + D-Bus session."""

import argparse
import ast
from dataclasses import dataclass, field
import json
import os
from pathlib import Path
import shutil
import signal
import subprocess
import sys
import tempfile
import time

TESTS_DIR = Path(__file__).resolve().parent
REPO_ROOT = TESTS_DIR.parent
if str(TESTS_DIR) not in sys.path:
    sys.path.insert(0, str(TESTS_DIR))

from native_test_session import run_private_session  # noqa: E402


@dataclass(frozen=True)
class LiveTestCase:
    label: str
    pkg: str
    test_name: str
    fixture: str  # "gtk_tree", "gtk_table", or "firefox"
    container: str = "box"
    terminal: bool = False
    terminal_mode: str = ""
    multi: bool = False
    list_role: bool = False
    html_name: str = ""
    window_name: str = ""
    spellcheck: bool = False
    extra_env: dict[str, str] = field(default_factory=dict)
    timeout_s: int = 35


DEFAULT_MATRIX: tuple[LiveTestCase, ...] = (
    LiveTestCase(
        label="TestNativeFlatReview",
        pkg="./internal/review",
        test_name="TestNativeFlatReview",
        fixture="gtk_tree",
        container="box",
        extra_env={"CTHULHU_NATIVE_FLAT": "1"},
        timeout_s=35,
    ),
    LiveTestCase(
        label="TestNativeTerminalFlatReview",
        pkg="./internal/review",
        test_name="TestNativeTerminalFlatReview",
        fixture="gtk_tree",
        container="box",
        terminal=True,
        terminal_mode="",
        extra_env={
            "CTHULHU_NATIVE_FLAT": "1",
            "CTHULHU_NATIVE_TERMINAL_FLAT": "1",
        },
        timeout_s=35,
    ),
    LiveTestCase(
        label="TestNativeGUIListTableSpeech",
        pkg="./internal/app",
        test_name="TestNativeGUIListTableSpeech",
        fixture="gtk_table",
        list_role=True,
        timeout_s=30,
    ),
    LiveTestCase(
        label="TestNativeFirefoxBaseline",
        pkg="./internal/atspi",
        test_name="TestNativeFirefoxBaseline",
        fixture="firefox",
        html_name="firefox-baseline.html",
        window_name="Cthulhu Firefox Baseline",
        timeout_s=55,
    ),
    LiveTestCase(
        label="TestNativeGUITablePresentation",
        pkg="./internal/atspi",
        test_name="TestNativeGUITablePresentation",
        fixture="gtk_table",
        timeout_s=30,
    ),
    LiveTestCase(
        label="TestNativeGUITableScreenLockRecovery",
        pkg="./internal/atspi",
        test_name="TestNativeGUITableScreenLockRecovery",
        fixture="gtk_table",
        timeout_s=30,
    ),
    LiveTestCase(
        label="TestNativeGUIListTableFocus",
        pkg="./internal/atspi",
        test_name="TestNativeGUIListTableFocus",
        fixture="gtk_table",
        list_role=True,
        timeout_s=30,
    ),
    LiveTestCase(
        label="TestNativeGUITableMultiselectionFocus[default]",
        pkg="./internal/atspi",
        test_name="TestNativeGUITableMultiselectionFocus",
        fixture="gtk_table",
        multi=True,
        timeout_s=30,
    ),
    LiveTestCase(
        label="TestNativeGUITableMultiselectionFocus[list_role]",
        pkg="./internal/atspi",
        test_name="TestNativeGUITableMultiselectionFocus",
        fixture="gtk_table",
        multi=True,
        list_role=True,
        timeout_s=30,
    ),
    LiveTestCase(
        label="TestNativeTreeCaptureDefunctAndShutdownInvalidation[list]",
        pkg="./internal/atspi",
        test_name="TestNativeTreeCaptureDefunctAndShutdownInvalidation",
        fixture="gtk_tree",
        container="list",
        timeout_s=35,
    ),
    LiveTestCase(
        label="TestNativeTreeCaptureDefunctAndShutdownInvalidation[box]",
        pkg="./internal/atspi",
        test_name="TestNativeTreeCaptureDefunctAndShutdownInvalidation",
        fixture="gtk_tree",
        container="box",
        timeout_s=35,
    ),
)


def wait_for(check, message: str, timeout: float = 15.0):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        val = check()
        if val:
            return val
        time.sleep(0.05)
    raise RuntimeError(message)


def stop_process(proc: subprocess.Popen | None, timeout: float = 3.0) -> None:
    """Terminate a process and its process group cleanly."""
    if proc is None or proc.poll() is not None:
        return
    try:
        os.killpg(proc.pid, signal.SIGTERM)
    except OSError:
        try:
            proc.terminate()
        except OSError:
            return
    try:
        proc.wait(timeout=timeout)
    except subprocess.TimeoutExpired:
        try:
            os.killpg(proc.pid, signal.SIGKILL)
        except OSError:
            try:
                proc.kill()
            except OSError:
                return
        try:
            proc.wait(timeout=timeout)
        except subprocess.TimeoutExpired:
            pass


def start_atspi_bus() -> tuple[subprocess.Popen, subprocess.Popen | None]:
    launcher = subprocess.Popen(
        ["/usr/libexec/at-spi-bus-launcher", "--launch-immediately"],
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        start_new_session=True,
    )

    def get_address():
        if launcher.poll() is not None:
            raise RuntimeError(f"at-spi-bus-launcher exited early: {launcher.returncode}")
        r = subprocess.run(
            [
                "gdbus", "call", "--session",
                "--dest", "org.a11y.Bus",
                "--object-path", "/org/a11y/bus",
                "--method", "org.a11y.Bus.GetAddress",
            ],
            capture_output=True, text=True,
        )
        if r.returncode == 0 and r.stdout.strip():
            return ast.literal_eval(r.stdout.strip())[0]
        return None

    try:
        addr = wait_for(get_address, "at-spi-bus-launcher failed to expose org.a11y.Bus", timeout=10)
    except Exception:
        stop_process(launcher)
        raise

    os.environ["AT_SPI_BUS_ADDRESS"] = addr
    os.environ["NO_AT_BRIDGE"] = "0"
    os.environ["GTK_A11Y"] = "atspi"
    os.environ["ACCESSIBILITY_ENABLED"] = "1"

    registryd = None
    check_reg = subprocess.run(
        [
            "gdbus", "call", "--address", addr,
            "--dest", "org.a11y.atspi.Registry",
            "--object-path", "/org/a11y/atspi/accessible/root",
            "--method", "org.freedesktop.DBus.Properties.Get",
            "org.a11y.atspi.Accessible", "Name",
        ],
        capture_output=True, text=True,
    )
    if check_reg.returncode != 0:
        registryd = subprocess.Popen(
            ["/usr/libexec/at-spi2-registryd"],
            env=dict(os.environ, AT_SPI_BUS_ADDRESS=addr),
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            start_new_session=True,
        )

        def reg_ready() -> bool:
            if registryd.poll() is not None:
                return False
            r = subprocess.run(
                [
                    "gdbus", "call", "--address", addr,
                    "--dest", "org.a11y.atspi.Registry",
                    "--object-path", "/org/a11y/atspi/accessible/root",
                    "--method", "org.freedesktop.DBus.Properties.Get",
                    "org.a11y.atspi.Accessible", "Name",
                ],
                capture_output=True, text=True,
            )
            return r.returncode == 0

        try:
            wait_for(reg_ready, "at-spi2-registryd did not become ready", timeout=5)
        except Exception as exc:
            print(f"WARN: {exc}", file=sys.stderr, flush=True)

    print(f"AT_SPI_BUS_ADDRESS={addr}", flush=True)
    return launcher, registryd


def find_window(name_regex: str, timeout: float = 15.0) -> str:
    def check():
        r = subprocess.run(
            ["xdotool", "search", "--onlyvisible", "--name", name_regex],
            capture_output=True, text=True,
        )
        lines = [line.strip() for line in r.stdout.splitlines() if line.strip()]
        return lines[0] if lines else None

    return wait_for(check, f"window matching {name_regex!r} missing", timeout=timeout)


def run_go_test(
    case: LiveTestCase,
    env_extra: dict[str, str],
    tags: str,
) -> dict:
    env = dict(os.environ)
    env.update(env_extra)
    env.setdefault("GOCACHE", "/tmp/cthulhu-go-cache")
    cmd = ["go", "test"]
    if tags:
        cmd += ["-tags", tags]
    cmd += [
        case.pkg,
        "-run", f"^{case.test_name}$",
        "-count=1",
        "-v",
        f"-timeout={case.timeout_s}s",
    ]
    t0 = time.monotonic()
    proc = subprocess.Popen(
        cmd,
        cwd=REPO_ROOT,
        env=env,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
        start_new_session=True,
    )
    try:
        stdout, stderr = proc.communicate(timeout=case.timeout_s + 15)
        dt = time.monotonic() - t0
        out = (stdout or "") + (stderr or "")
        status = "PASS" if proc.returncode == 0 else "FAIL"
        if f"--- SKIP: {case.test_name}" in out:
            status = "SKIP"
    except subprocess.TimeoutExpired:
        stop_process(proc, timeout=3.0)
        stdout, stderr = proc.communicate()
        dt = time.monotonic() - t0
        out = (stdout or "") + (stderr or "") + "\n[TIMEOUT]"
        status = "TIMEOUT"

    rec = {
        "label": case.label,
        "pkg": case.pkg,
        "test": case.test_name,
        "tags": tags,
        "status": status,
        "elapsed_s": round(dt, 2),
        "output": out,
    }
    print(f"=== [{status}] {case.label} ({dt:.2f}s) ===", flush=True)
    if status != "PASS":
        for line in out.splitlines()[-40:]:
            print("  " + line, flush=True)
    else:
        for line in out.splitlines():
            if line.startswith("--- PASS") or line.startswith("PASS") or line.startswith("ok "):
                print("  " + line, flush=True)
    return rec


def run_with_gtk_tree(case: LiveTestCase, tags: str) -> dict:
    fenv = dict(
        os.environ,
        CTHULHU_TREE_CONTAINER=case.container,
        CTHULHU_VTE_MODE=case.terminal_mode,
    )
    script = TESTS_DIR / ("vte_terminal.py" if case.terminal else "gtk_tree.py")
    fixture = subprocess.Popen(
        [sys.executable, str(script)],
        env=fenv,
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
        start_new_session=True,
    )
    try:
        win = find_window("^Cthulhu Tree Probe$")
        subprocess.run(["xdotool", "windowfocus", win], check=True)
        time.sleep(0.2)
        tenv = {
            "CTHULHU_NATIVE_ATSPI": "1",
            "CTHULHU_TREE_WINDOW": win,
            "CTHULHU_TREE_CONTAINER": case.container,
            "CTHULHU_VTE_MODE": case.terminal_mode,
        }
        tenv.update(case.extra_env)
        return run_go_test(case, tenv, tags=tags)
    finally:
        stop_process(fixture)
        time.sleep(0.15)


def run_with_gtk_table(case: LiveTestCase, tags: str) -> dict:
    fenv = dict(os.environ)
    if case.multi:
        fenv["CTHULHU_GTK_TABLE_MULTI"] = "1"
    if case.list_role:
        fenv["CTHULHU_GTK_TABLE_LIST"] = "1"
    fixture = subprocess.Popen(
        [sys.executable, str(TESTS_DIR / "gtk_table.py")],
        env=fenv,
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
        start_new_session=True,
    )
    try:
        win = find_window("^Table presentation probe$")
        subprocess.run(["xdotool", "windowfocus", win], check=True)
        time.sleep(0.2)
        tenv = {
            "CTHULHU_NATIVE_GUI_TABLE": "1",
            "CTHULHU_GUI_TABLE_WINDOW": win,
        }
        if case.list_role:
            tenv["CTHULHU_NATIVE_GUI_LIST_TABLE"] = "1"
        if case.multi:
            tenv["CTHULHU_NATIVE_GUI_TABLE_MULTI"] = "1"
        tenv.update(case.extra_env)
        return run_go_test(case, tenv, tags=tags)
    finally:
        stop_process(fixture)
        time.sleep(0.15)


def run_with_firefox(case: LiveTestCase, tags: str) -> dict:
    browser = os.environ.get("CTHULHU_FIREFOX") or shutil.which("firefox")
    if not browser:
        return {
            "label": case.label,
            "pkg": case.pkg,
            "test": case.test_name,
            "tags": tags,
            "status": "FAIL",
            "elapsed_s": 0.0,
            "output": "firefox binary not found (set CTHULHU_FIREFOX or install firefox)",
        }
    page = TESTS_DIR / case.html_name
    with tempfile.TemporaryDirectory(prefix="cth-ff-") as profile:
        prefs = (
            'user_pref("datareporting.policy.firstRunURL", "");\n'
            'user_pref("browser.startup.homepage_override.mstone", "ignore");\n'
        )
        if case.spellcheck:
            prefs += (
                'user_pref("layout.spellcheckDefault", 2);\n'
                'user_pref("spellchecker.dictionary", "en-US");\n'
            )
        Path(profile, "user.js").write_text(prefs, encoding="utf-8")
        with tempfile.TemporaryFile() as log:
            fenv = dict(os.environ, MOZ_ACCESSIBILITY_ENABLED="1")
            proc = subprocess.Popen(
                [browser, "--no-remote", "--profile", profile, "--new-window", page.resolve().as_uri()],
                env=fenv,
                stdout=log,
                stderr=log,
                start_new_session=True,
            )
            try:
                win = find_window(case.window_name, timeout=30)
                subprocess.run(["xdotool", "windowfocus", win], check=True)
                time.sleep(0.5)
                tenv = {"CTHULHU_NATIVE_FIREFOX": "1"}
                tenv.update(case.extra_env)
                return run_go_test(case, tenv, tags=tags)
            finally:
                stop_process(proc, timeout=5.0)
                time.sleep(0.2)


def run_case(case: LiveTestCase, tags: str) -> dict:
    try:
        if case.fixture == "gtk_tree":
            return run_with_gtk_tree(case, tags)
        if case.fixture == "gtk_table":
            return run_with_gtk_table(case, tags)
        if case.fixture == "firefox":
            return run_with_firefox(case, tags)
        raise ValueError(f"unknown fixture: {case.fixture!r}")
    except Exception as exc:
        print(f"=== [FAIL] {case.label} (fixture error: {exc}) ===", flush=True)
        return {
            "label": case.label,
            "pkg": case.pkg,
            "test": case.test_name,
            "tags": tags,
            "status": "FAIL",
            "elapsed_s": 0.0,
            "output": f"fixture error: {exc}",
        }


def select_cases(only: list[str] | None) -> tuple[list[LiveTestCase], list[str]]:
    if not only:
        return list(DEFAULT_MATRIX), []
    wanted = set(only)
    selected = [c for c in DEFAULT_MATRIX if c.label in wanted or c.test_name in wanted]
    matched_tokens = {
        tok
        for tok in wanted
        if any(c.label == tok or c.test_name == tok for c in DEFAULT_MATRIX)
    }
    unmatched = [tok for tok in only if tok not in matched_tokens]
    return selected, unmatched


def print_matrix(cases: tuple[LiveTestCase, ...]) -> None:
    print(f"Live pure-Go AT-SPI test matrix ({len(cases)} tests):")
    for idx, case in enumerate(cases, start=1):
        print(f"  {idx:2d}. {case.label:<60s} {case.pkg:<18s} [{case.fixture}]")


def print_summary_table(results: list[dict]) -> None:
    print("\nSummary:")
    label_w = max((len(r["label"]) for r in results), default=10)
    header = f"  {'STATUS':<7s} {'DURATION':>8s}  {'TEST':<{label_w}s}"
    print(header)
    print("  " + "-" * (len(header) - 2))
    passed = 0
    total_s = 0.0
    for r in results:
        status = r["status"]
        if status == "PASS":
            passed += 1
        dt = float(r.get("elapsed_s", 0.0))
        total_s += dt
        print(f"  {status:<7s} {dt:7.2f}s  {r['label']:<{label_w}s}")
    print(f"\nResult: {passed}/{len(results)} passed ({total_s:.2f}s test time)")


def run_inside(cases: list[LiveTestCase], tags: str, results_file: Path) -> int:
    launcher, registryd = start_atspi_bus()
    results: list[dict] = []
    try:
        for case in cases:
            results.append(run_case(case, tags))
        results_file.write_text(json.dumps(results, indent=2), encoding="utf-8")
        return 0 if results and all(r["status"] == "PASS" for r in results) else 1
    finally:
        stop_process(registryd)
        stop_process(launcher)


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    parser = argparse.ArgumentParser(
        description="Run live native AT-SPI Go tests in a private Xvfb + D-Bus session."
    )
    parser.add_argument(
        "--tags",
        default="atspi_purego",
        help="Go build tags to pass to 'go test' (default: atspi_purego).",
    )
    parser.add_argument(
        "--list",
        action="store_true",
        help="Print the test matrix and exit 0.",
    )
    parser.add_argument(
        "--only",
        action="append",
        default=[],
        metavar="NAME",
        help="Filter tests by label or Go test name (repeatable).",
    )
    parser.add_argument(
        "--json",
        dest="json_path",
        default=None,
        metavar="PATH",
        help="Write JSON results to PATH.",
    )
    parser.add_argument("--inside", action="store_true", help=argparse.SUPPRESS)
    parser.add_argument("--results-file", default=None, help=argparse.SUPPRESS)
    return parser.parse_args(argv)


def main(argv: list[str] | None = None) -> int:
    args = parse_args(argv)

    if args.list:
        print_matrix(DEFAULT_MATRIX)
        return 0

    selected, unmatched = select_cases(args.only)
    if unmatched:
        print(f"ERROR: unknown --only filter(s): {', '.join(unmatched)}", file=sys.stderr)
        print("Use --list to see valid labels and test names.", file=sys.stderr)
        return 1
    if not selected:
        print("ERROR: no tests selected.", file=sys.stderr)
        return 1

    if args.inside:
        if not args.results_file:
            print("ERROR: --results-file is required with --inside", file=sys.stderr)
            return 2
        return run_inside(selected, args.tags, Path(args.results_file))

    with tempfile.TemporaryDirectory(prefix="cth-live-") as out_dir:
        results_file = Path(out_dir) / "results.json"
        read_fd, write_fd = os.pipe()
        xvfb = subprocess.Popen(
            ["Xvfb", "-displayfd", str(write_fd), "-screen", "0", "1920x1080x24", "-nolisten", "tcp"],
            pass_fds=(write_fd,),
            stderr=subprocess.DEVNULL,
            start_new_session=True,
        )
        os.close(write_fd)
        try:
            with os.fdopen(read_fd) as reader:
                display = reader.readline().strip()
            if not display:
                raise RuntimeError("Xvfb failed to start")

            cmd = [
                "dbus-run-session",
                "--",
                sys.executable,
                str(Path(__file__).resolve()),
                "--inside",
                "--tags",
                args.tags,
                "--results-file",
                str(results_file),
            ]
            for name in args.only:
                cmd += ["--only", name]

            session_env = dict(os.environ, DISPLAY=":" + display, XDG_SESSION_TYPE="x11")
            total_timeout = sum(c.timeout_s + 45 for c in selected) + 60
            run_private_session(
                cmd,
                env=session_env,
                check=False,
                timeout=total_timeout,
            )
        finally:
            stop_process(xvfb)

        if not results_file.exists():
            print("ERROR: live test session exited without writing results.", file=sys.stderr)
            return 1

        results = json.loads(results_file.read_text(encoding="utf-8"))

    if args.json_path:
        dest = Path(args.json_path)
        dest.parent.mkdir(parents=True, exist_ok=True)
        dest.write_text(json.dumps(results, indent=2), encoding="utf-8")
        print(f"Wrote {len(results)} result(s) to {dest}")

    print_summary_table(results)
    return 0 if results and all(r["status"] == "PASS" for r in results) else 1


if __name__ == "__main__":
    sys.exit(main())
