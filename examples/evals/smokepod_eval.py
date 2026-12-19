"""Shared executable boundary for the promptfoo and Inspect examples."""

import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
from threading import Event, Thread
import time


def _read(pipe, limit, results, key):
    try:
        data = pipe.read(limit + 1)
        if len(data) > limit:
            results[key] = ValueError("smokepod output limit exceeded")
        else:
            results[key] = data
    except BaseException as exc:
        results[key] = exc
    finally:
        try:
            pipe.close()
        except OSError:
            pass


def _unique(pairs):
    obj = dict(pairs)
    if len(obj) != len(pairs):
        raise ValueError("duplicate field")
    return obj


def _kill_group(pid):
    try:
        os.killpg(pid, signal.SIGKILL)
    except ProcessLookupError:
        pass
    except PermissionError:
        # On Darwin, XNU killpg1 raises EPERM when every remaining member of
        # the process group is already a zombie or exiting.
        if sys.platform != "darwin":
            raise


def _invoke(argv, cwd, env, deadline, cancel):
    if cancel.is_set() or time.monotonic() >= deadline:
        raise TimeoutError("smokepod timed out")
    process = subprocess.Popen(
        argv, cwd=cwd, env=env, start_new_session=os.name == "posix",
        stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
    )
    results = {}
    out = Thread(target=_read, args=(process.stdout, 17 << 20, results, "out"), daemon=True)
    err = Thread(target=_read, args=(process.stderr, 64 << 10, results, "err"), daemon=True)
    out.start()
    err.start()
    clean = False
    try:
        while process.poll() is None or out.is_alive() or err.is_alive():
            if cancel.wait(0.02) or time.monotonic() >= deadline:
                raise TimeoutError("smokepod timed out")
            for key in ("out", "err"):
                if isinstance(results.get(key), BaseException):
                    raise results[key]
        for key in ("err", "out"):
            if isinstance(results.get(key), BaseException):
                raise results[key]
        raw = results["out"]
        clean = True
    finally:
        if process.poll() is None:
            # SIGTERM lets the CLI stop the separate target group. On
            # Windows the CLI owns a kill-on-close job from target creation.
            process.terminate()
            try:
                process.wait(timeout=12)
            except subprocess.TimeoutExpired:
                if os.name == "posix":
                    _kill_group(process.pid)
                else:
                    process.kill()
                try:
                    process.wait(timeout=2)
                except subprocess.TimeoutExpired:
                    pass
        if not clean and os.name == "posix":
            _kill_group(process.pid)
        if not clean:
            out.join(0.2)
            err.join(0.2)
    try:
        report = json.loads(raw.decode("utf-8"), object_pairs_hook=_unique)
    except (ValueError, RecursionError) as exc:
        raise ValueError(f"invalid smokepod JSON (exit {process.returncode})") from exc
    if not isinstance(report, dict) or type(report.get("version")) is not int or report["version"] != 1:
        raise ValueError("expected a version 1 smokepod report")
    if cancel.is_set() or time.monotonic() >= deadline:
        raise TimeoutError("smokepod timed out")
    return process.returncode, raw, report


def _details(report, status):
    lines = [f"smokepod check exited {status}"]
    for error in report["errors"][:3]:
        case = error.get("case", {}).get("id", "")
        lines.append(f'{case} {error["stage"]}: {error["message"]}'[:400])
    for result in report["results"]:
        if result["status"] == "fail":
            for diff in result["differences"][:3]:
                expected, actual = diff["expected"], diff["actual"]
                want = expected.get("preview", expected["kind"])
                got = actual.get("preview", actual["kind"])
                lines.append(f'{result["id"]} {diff["field"]}: expected {want[:120]}, got {got[:120]}')
            if len(lines) >= 8:
                break
    return "\n".join(lines)[:2048]


def _check(metadata, cwd, work, cancel):
    cwd = Path(cwd).resolve(strict=True)
    for name in ("smokepod_suite", "smokepod_target"):
        if not isinstance(metadata.get(name), str) or not metadata[name]:
            raise ValueError(f"set {name} explicitly")
    suite, target = metadata["smokepod_suite"], metadata["smokepod_target"]
    cli = os.environ.get("SMOKEPOD_CLI", "")
    if not Path(cli).is_absolute() or (os.name == "nt" and Path(cli).suffix.lower() != ".exe"):
        raise ValueError("set SMOKEPOD_CLI to an absolute smokepod executable path")
    timeout = metadata.get("smokepod_timeout", 180)
    if type(timeout) not in (int, float) or not 0 < timeout <= 600:
        raise ValueError("smokepod_timeout must be a positive number up to 600 seconds")
    deadline = time.monotonic() + timeout
    env = {"TMP": str(work), "TEMP": str(work), "TMPDIR": str(work)}
    if os.name == "nt":
        env["SystemRoot"] = os.environ["SystemRoot"]
    status, raw, report = _invoke(
        [cli, "check", "--suite", suite, "--target", target, "--json"],
        cwd, env, deadline, cancel,
    )
    if report["errors"] != [] or status not in (0, 1):
        return False, _details(report, status)
    cases, results = report["cases"], report["results"]
    if not cases or len(cases) != len(results) or "drift" in report or "passed" in report:
        raise ValueError("incomplete smokepod check report")
    seen = set()
    failed = False
    for case, result in zip(cases, results):
        key = (case["id"], case["variant"], case["platform"])
        if key in seen or key != (result["id"], result["variant"], result["platform"]):
            raise ValueError("duplicate or mismatched smokepod case")
        seen.add(key)
        launches = result["mcp"]["launches"] if "steps" in case else [result["launch"]]
        if not launches or any(launch["pid"] <= 0 for launch in launches):
            raise ValueError("missing launch evidence")
        if result["status"] != ("fail" if result["differences"] else "pass"):
            raise ValueError("inconsistent smokepod result")
        failed |= result["status"] == "fail"
    if status != int(failed) or report["target"]["path"] != os.path.normpath(os.path.join(cwd, target)):
        raise ValueError("smokepod check status or target mismatch")

    # Have Go resolve the whole suite again and validate the original bytes.
    expected, path = work / "expected.json", work / "check.json"
    run = {"os": "windows" if sys.platform == "win32" else sys.platform,
           "arch": report["arch"], "sha256": report["target"]["sha256"]}
    expected.write_text(json.dumps({"version": 1, "runs": [run]}), encoding="utf-8")
    path.write_bytes(raw)
    code, _, collection = _invoke(
        [cli, "reports", "--suite", suite, "--expected", expected, "--report", path, "--json"],
        cwd, env, deadline, cancel,
    )
    if code != status or collection["errors"] != [] or collection["reports"] != [report]:
        raise ValueError("smokepod rejected the report or selection")
    if failed:
        return False, _details(report, status)
    return True, "1 case passed" if len(cases) == 1 else f"{len(cases)} cases passed"


def grade(metadata: dict, cwd: Path, cancel: Event) -> tuple[bool, str]:
    try:
        with tempfile.TemporaryDirectory() as directory:
            return _check(metadata, cwd, Path(directory).resolve(), cancel)
    except (OSError, ValueError, subprocess.SubprocessError) as exc:
        return False, f"smokepod: {exc}"[:2048]
    except (KeyError, TypeError, AttributeError, IndexError):
        return False, "invalid smokepod inputs or report"
