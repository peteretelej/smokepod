"""Exercise both platform entry points with native commands and real processes."""

import asyncio
import copy
import ctypes
import importlib.util
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
from threading import Event
import time
from types import SimpleNamespace
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parent
REPO = ROOT.parents[1]
EXT = ".exe" if os.name == "nt" else ""
SUITE = ROOT / "demo" / "suite.json"

sys.path.insert(0, str(ROOT))
sys.path.insert(0, str(ROOT / "inspect"))
import smokepod_eval
from promptfoo.smokepod_assert import get_assert

if importlib.util.find_spec("inspect_ai") is None:
    scorer = SimpleNamespace(
        CORRECT="C", INCORRECT="I", Score=SimpleNamespace, Scorer=object, Target=object,
        accuracy=lambda: None, stderr=lambda: None, scorer=lambda **kwargs: lambda fn: fn,
    )
    with patch.dict(sys.modules, {
        "inspect_ai.scorer": scorer,
        "inspect_ai.solver": SimpleNamespace(TaskState=object),
    }):
        from smokepod_scorer import smokepod_parity
else:
    from smokepod_scorer import smokepod_parity


def running(pid):
    if os.name == "nt":
        kernel = ctypes.WinDLL("kernel32", use_last_error=True)
        kernel.OpenProcess.restype = ctypes.c_void_p
        handle = kernel.OpenProcess(0x100000, False, pid)  # SYNCHRONIZE
        if handle is None:
            if ctypes.get_last_error() == 87:  # ERROR_INVALID_PARAMETER
                return False
            raise ctypes.WinError(ctypes.get_last_error())
        handle = ctypes.c_void_p(handle)
        try:
            status = kernel.WaitForSingleObject(handle, 0)
            if status not in (0, 258):
                raise ctypes.WinError(ctypes.get_last_error())
            return status == 258
        finally:
            kernel.CloseHandle(handle)
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    return True


class Adapters(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        temp = tempfile.TemporaryDirectory(prefix="eval test ")
        cls.addClassCleanup(temp.cleanup)
        cls.directory = Path(temp.name).resolve(strict=True)

        def build(name, pkg, *flags):
            path = cls.directory / (name + EXT)
            subprocess.run(["go", "build", "-o", path, *flags, pkg],
                           cwd=REPO, timeout=120, check=True)
            return str(path)

        cls.cli = build("trusted", "./cmd/smokepod")
        cls.app = build("app", "./examples/evals/demo/native")
        cls.candidate = build("candidate", "./examples/evals/demo/native",
                              "-ldflags", "-X main.version=2.0")
        cls.helper = build("smokepod", "./examples/evals/testdata/adapter")
        cls.peer = build("peer", "./pkg/smokepod/testdata/mcp")
        cls.metadata = {"smokepod_suite": str(SUITE), "smokepod_target": cls.app}
        report = subprocess.run(
            [cls.cli, "check", "--suite", SUITE, "--target", cls.app, "--json"],
            cwd=REPO, timeout=30, capture_output=True, check=True,
        )
        cls.report = json.loads(report.stdout)

    def setUp(self):
        env = patch.dict(os.environ, SMOKEPOD_CLI=self.cli, PATH=str(self.directory))
        env.start()
        self.addCleanup(env.stop)

    def both(self, metadata, passed, *details):
        prompt = get_assert(self.app, {"vars": metadata})
        score = asyncio.run(smokepod_parity()(SimpleNamespace(metadata=metadata),
                                               SimpleNamespace(text=self.app)))
        self.assertEqual(prompt["pass"], passed, prompt)
        self.assertEqual(prompt["score"], float(passed))
        self.assertEqual(score.value, "C" if passed else "I", score.explanation)
        for message in [prompt["reason"], score.explanation]:
            self.assertLessEqual(len(message), 2048)
            for detail in details:
                self.assertIn(detail, message)

    def test_real_checks(self):
        self.both(self.metadata, True, "3")
        self.both(dict(self.metadata, smokepod_target=self.candidate),
                  False, "version", "usage", "app 2.0", "stdout")
        self.both(dict(self.metadata, smokepod_target=self.app + " "), False, "configuration")
        self.both(dict(self.metadata, smokepod_suite="missing"), False, "configuration")

        suite = self.directory / "session.json"
        args = {"smokepod_suite": str(suite), "smokepod_target": self.peer}
        for mode, expected, passed, detail in [
            ("", 1, True, "1 case"), ("", 2, False, "steps/1/values"), ("drop", 1, False, "step 1"),
        ]:
            step = {"call": "echo", "arguments": {"n": 1},
                    "expect": {"values": {"/structuredContent/n": expected}}}
            case = {"id": "rpc", "input": {"mode": mode, "report": ""}, "steps": [step]}
            suite.write_text(json.dumps({"version": 1, "cases": [case]}), encoding="utf-8")
            self.both(args, passed, detail)

    def test_grade_resolves_linked_cwd(self):
        real = self.directory / "linked_real"
        real.mkdir()
        (real / "suite.json").write_bytes(SUITE.read_bytes())
        app = real / ("app" + EXT)
        app.write_bytes(Path(self.app).read_bytes())
        if os.name != "nt":
            os.chmod(app, 0o700)
        link = self.directory / "linked_cwd"
        if os.name == "nt":
            try:
                os.symlink(real, link, target_is_directory=True)
            except OSError:
                subprocess.run(
                    ["cmd", "/c", "mklink", "/J", str(link), str(real)],
                    check=True, capture_output=True,
                )
        else:
            os.symlink(real, link)
        self.addCleanup(
            lambda: os.rmdir(link) if os.name == "nt" and os.path.lexists(link) else link.unlink(missing_ok=True)
        )
        passed, reason = smokepod_eval.grade(
            {"smokepod_suite": "suite.json", "smokepod_target": "./app" + EXT},
            link, Event(),
        )
        self.assertTrue(passed, reason)
        self.assertIn("3", reason)
        missing_ok, missing_reason = smokepod_eval.grade(
            {"smokepod_suite": "suite.json", "smokepod_target": "./app" + EXT},
            self.directory / "nonexistent_cwd", Event(),
        )
        self.assertFalse(missing_ok)
        self.assertIn("smokepod:", missing_reason)

    def test_requires_explicit_inputs(self):
        self.both({}, False, "smokepod_suite")
        self.both({"smokepod_suite": str(SUITE)}, False, "smokepod_target")
        for timeout in [0, -1, float("inf"), float("nan"), True, "unlimited"]:
            self.both(dict(self.metadata, smokepod_timeout=timeout), False, "timeout")
        os.environ["SMOKEPOD_CLI"] = self.cli + ".missing"
        self.both(self.metadata, False, "smokepod")
        os.environ["SMOKEPOD_CLI"] = "./smokepod"
        self.both(self.metadata, False, "absolute")

    def test_contradictory_reports(self):
        def changed(**values):
            result = copy.deepcopy(self.report)
            result["results"][0].update(values)
            return result

        first, *rest = self.report["results"]
        cases = self.report["cases"]
        invalid = {
            "legacy": {"passed": True, "drift": []},
            "legacy mixed": dict(self.report, drift=[]),
            "version": dict(self.report, version=2),
            "bool": dict(self.report, version=True),
            "no selection": dict(self.report, cases=[], results=[]),
            "no results": dict(self.report, results=[]),
            "partial": dict(self.report, results=rest),
            "omitted case": dict(self.report, cases=cases[1:], results=rest),
            "duplicate": dict(self.report, cases=[cases[0]] * 2, results=[first] * 2),
            "duplicate result": dict(self.report, results=[first, first, rest[-1]]),
            "launch": changed(launch=None),
            "pid": changed(launch=dict(first["launch"], pid=0)),
            "stream": changed(stderr={}),
            "identity": changed(variant="other"),
            "different target": dict(self.report, target=dict(self.report["target"], path="other")),
            "grade": changed(status="skip"),
            "differences": changed(differences=[{}]),
            "contradiction": changed(status="fail"),
            "error": dict(self.report, errors=[{"stage": "execution", "message": "failed"}]),
        }
        missing = changed()
        del missing["results"][0]["launch"]
        invalid["omitted launch"] = missing
        os.environ["SMOKEPOD_CLI"] = self.helper
        self.replay(json.dumps(self.report).encode(), 0, passed=True)
        for label, report in invalid.items():
            with self.subTest(label):
                self.replay(json.dumps(report).encode(), 0)

    def replay(self, output, status, passed=False):
        (self.directory / "status").write_text(str(status), encoding="utf-8")
        (self.directory / "report").write_bytes(output)
        self.both(self.metadata, passed)

    def test_transport_and_exit(self):
        os.environ["SMOKEPOD_CLI"] = self.helper
        raw = json.dumps(self.report).encode()
        for output in [b"", b"{", b"\xff", raw * 2, b'{"version":1,' + raw[1:],
                       b"0" * (17 << 20)]:
            with self.subTest(size=len(output)):
                self.replay(output, 0)
        for status in [1, 2, 3, 17]:
            self.replay(raw, status)
        self.replay(b"x" * 100000, 99)

    def waiting(self):
        marker = self.directory / "pids"
        suite = self.directory / "wait.json"
        case = {"id": "wait", "args": ["wait", str(marker)]}
        suite.write_text(json.dumps({"version": 1, "cases": [case]}), encoding="utf-8")
        self.addCleanup(marker.unlink, missing_ok=True)
        return marker, {"smokepod_target": self.helper, "smokepod_suite": str(suite)}

    def assert_stopped(self, marker):
        pids = [int(pid) for pid in marker.read_text(encoding="utf-8").split()]
        self.assertEqual(len(pids), 2)
        end = time.monotonic() + 2
        while any(map(running, pids)) and time.monotonic() < end:
            time.sleep(0.02)
        self.assertFalse(any(map(running, pids)), pids)

    def test_timeout(self):
        marker, metadata = self.waiting()
        metadata["smokepod_timeout"] = 2
        prompt = get_assert("", {"vars": metadata})
        self.assertFalse(prompt["pass"])
        self.assertIn("timed out", prompt["reason"])
        self.assert_stopped(marker)
        marker.unlink()
        score = asyncio.run(smokepod_parity()(SimpleNamespace(metadata=metadata), None))
        self.assertEqual(score.value, "I")
        self.assertIn("timed out", score.explanation)
        self.assert_stopped(marker)

    def test_inspect_cancellation(self):
        marker, metadata = self.waiting()

        async def cancel():
            task = asyncio.create_task(smokepod_parity()(SimpleNamespace(metadata=metadata), None))
            for _ in range(250):
                if marker.exists() or task.done():
                    break
                await asyncio.sleep(0.02)
            self.assertTrue(marker.exists())
            task.cancel()
            with self.assertRaises(asyncio.CancelledError):
                await asyncio.wait_for(task, 15)

        asyncio.run(cancel())
        self.assert_stopped(marker)

    def test_inherited_pipe_holder_respects_timeout(self):
        marker = self.directory / "holder.pid"
        self.addCleanup(marker.unlink, missing_ok=True)
        child_code = (
            "import pathlib, subprocess, sys; "
            "p = subprocess.Popen([sys.executable, '-c', 'import time; time.sleep(30)'], close_fds=False); "
            "pathlib.Path(sys.argv[1]).write_text(str(p.pid), encoding='utf-8')"
        )
        started = time.monotonic()
        with self.assertRaises(TimeoutError):
            smokepod_eval._invoke(
                [sys.executable, "-c", child_code, str(marker)],
                self.directory, dict(os.environ), started + 1.0, Event(),
            )
        elapsed = time.monotonic() - started
        self.assertLess(elapsed, 6.0)
        holder_pid = int(marker.read_text(encoding="utf-8").strip())
        if os.name == "posix":
            end = time.monotonic() + 2
            while running(holder_pid) and time.monotonic() < end:
                time.sleep(0.02)
            self.assertFalse(running(holder_pid), holder_pid)
        elif running(holder_pid):
            try:
                os.kill(holder_pid, signal.SIGTERM)
            except OSError:
                pass
