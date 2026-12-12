"""Runs the tests, benchmarks or coverage of a Python project for CharmIDE.

Arguments: result file, mode (unit, bench, cover), project directory, active file, name filter.
"""
import ast
import asyncio
import importlib
import importlib.util
import inspect
import json
import os
import sys
import threading
import time
import traceback
import unittest

RESULT, MODE, ROOT, FILE, FILTER = sys.argv[1:6]
ROOT, FILE = os.path.abspath(ROOT), os.path.abspath(FILE)
out = {"runner": "", "units": [], "benchmarks": [], "coverage": []}


def parse(path):
    try:
        with open(path, "rb") as f:
            return ast.parse(f.read())
    except (OSError, SyntaxError, ValueError):
        return None


def has_tests(path):
    tree = parse(path)
    for node in tree.body if tree else ():
        if isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef)) and node.name.startswith("test"):
            return True
        if isinstance(node, ast.ClassDef) and any(
            isinstance(m, (ast.FunctionDef, ast.AsyncFunctionDef)) and m.name.startswith("test") for m in node.body
        ):
            return True
    return False


def is_test_file(path):
    name = os.path.basename(path)
    return name == "conftest.py" or name.endswith(".py") and (name.startswith("test_") or name.endswith("_test.py"))


def test_files():
    if has_tests(FILE) or os.path.basename(FILE) != FILE and is_test_file(FILE) and parse(FILE) is None:
        return [FILE]
    found = []
    for top, dirs, files in os.walk(ROOT):
        dirs[:] = sorted(
            d for d in dirs
            if not d.startswith(".") and d not in ("__pycache__", "node_modules")
            and not os.path.exists(os.path.join(top, d, "pyvenv.cfg"))
        )
        found += [os.path.join(top, f) for f in sorted(files) if is_test_file(f) and f != "conftest.py"]
    return found


def load(path):
    """Imports a file under the name the rest of the project knows it by."""
    top, name = os.path.split(path)
    name = os.path.splitext(name)[0]
    while os.path.exists(os.path.join(top, "__init__.py")):
        top, pkg = os.path.split(top)
        name = pkg + "." + name
    if top not in sys.path:
        sys.path.insert(0, top)
    known = sys.modules.get(name)
    if known is None:
        spec = importlib.util.find_spec(name)
        if spec and spec.origin and os.path.abspath(spec.origin) == path:
            return importlib.import_module(name)
    elif os.path.abspath(getattr(known, "__file__", None) or "") == path:
        return known
    spec = importlib.util.spec_from_file_location("%s (%s)" % (name, top), path)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


def load_or_report(path):
    try:
        return load(path)
    except BaseException as e:
        traceback.print_exc()
        add(os.path.basename(path), "failed", 0, path, where(e, path), "cannot be imported: %s: %s" % (type(e).__name__, e))


def add(name, outcome, ms, file="", line=0, details=""):
    out["units"].append({"name": name, "outcome": outcome, "ms": ms, "file": file, "line": line, "details": details})


def where(exc, path):
    """The last line of path in an exception's traceback."""
    if isinstance(exc, SyntaxError) and exc.filename == path:
        return exc.lineno or 0
    return next((f.lineno for f in reversed(traceback.extract_tb(exc.__traceback__)) if os.path.abspath(f.filename) == path), 0)


def location(fn):
    code = getattr(inspect.unwrap(getattr(fn, "__func__", fn)), "__code__", None)
    return (os.path.abspath(code.co_filename), code.co_firstlineno) if code else ("", 0)


def needs_arguments(fn):
    return any(
        p.default is p.empty and p.kind not in (p.VAR_POSITIONAL, p.VAR_KEYWORD)
        for p in inspect.signature(fn).parameters.values()
    )


class Function(unittest.TestCase):
    """A test function outside any class."""

    def __init__(self, name, fn):
        super().__init__()
        self.name, self.fn = name, fn

    def id(self):
        return self.name

    __str__ = id

    def runTest(self):
        if needs_arguments(self.fn):
            self.skipTest("its arguments are pytest fixtures; pytest is not installed")
        result = self.fn()
        if inspect.iscoroutine(result):
            asyncio.run(result)


class Result(unittest.TextTestResult):
    def startTest(self, test):
        super().startTest(test)
        self.began = time.perf_counter()

    def note(self, test, outcome, exc=None, details="", name=""):
        fn = getattr(test, "fn", None) or getattr(test, getattr(test, "_testMethodName", ""), None)
        file, line = location(fn) if fn else ("", 0)
        if exc is not None:
            line = where(exc, file) or line
            details = ("%s: %s" % (type(exc).__name__, exc)).strip().split("\n")[0].rstrip(": ")
        if not name:
            cls = type(test).__name__ + "."
            name = test.id() if not hasattr(test, "_testMethodName") or isinstance(test, Function) else cls + test._testMethodName
        add(name, outcome, (time.perf_counter() - getattr(self, "began", time.perf_counter())) * 1000, file, line, details)

    def addSuccess(self, test):
        super().addSuccess(test)
        self.note(test, "passed")

    def addFailure(self, test, err):
        super().addFailure(test, err)
        self.note(test, "failed", err[1])

    def addError(self, test, err):
        super().addError(test, err)
        self.note(test, "failed", err[1])

    def addSkip(self, test, reason):
        super().addSkip(test, reason)
        self.note(test, "skipped", details=reason)

    def addExpectedFailure(self, test, err):
        super().addExpectedFailure(test, err)
        self.note(test, "passed", details="failed, as expected")

    def addUnexpectedSuccess(self, test):
        super().addUnexpectedSuccess(test)
        self.note(test, "failed", details="passed, but a failure was expected")

    def addSubTest(self, test, subtest, err):
        super().addSubTest(test, subtest, err)
        if err is not None:
            self.note(test, "failed", err[1], name="%s %s" % (test._testMethodName, subtest._subDescription()))


def flatten(suite):
    for t in suite:
        if isinstance(t, unittest.TestSuite):
            yield from flatten(t)
        else:
            yield t


def run_unittest(files):
    out["runner"] = "python -m unittest"
    suite = unittest.TestSuite()
    for path in files:
        mod = load_or_report(path)
        if mod is None:
            continue
        for t in flatten(unittest.defaultTestLoader.loadTestsFromModule(mod)):
            if not FILTER or FILTER in (getattr(t, "_testMethodName", ""), type(t).__name__):
                suite.addTest(t)
        for name, fn in list(vars(mod).items()):
            if name.startswith("test") and inspect.isfunction(fn) and fn.__module__ == mod.__name__ and FILTER in ("", name):
                suite.addTest(Function(name, fn))
    if suite.countTestCases():
        unittest.TextTestRunner(resultclass=Result, verbosity=0).run(suite)


def run_pytest(files):
    import pytest

    out["runner"] = "python -m pytest"

    class Plugin:
        def pytest_collection_modifyitems(self, config, items):
            if FILTER:
                items[:] = [
                    i for i in items
                    if FILTER in (i.name, getattr(i, "originalname", None), getattr(getattr(i, "cls", None), "__name__", None))
                ]

        def pytest_collectreport(self, report):
            if report.failed:
                add(os.path.basename(report.nodeid), "failed", 0, os.path.join(ROOT, report.nodeid), 1, "cannot be collected")

        def pytest_runtest_logreport(self, report):
            if report.when == "call" or report.when == "setup" and not report.passed or report.when == "teardown" and report.failed:
                file, line, name = report.location
                file, details = os.path.join(ROOT, file), ""
                if report.failed:
                    crash = getattr(report.longrepr, "reprcrash", None)
                    if crash:
                        details = crash.message.split("\n")[0]
                        if os.path.abspath(crash.path) == os.path.abspath(file):
                            line = crash.lineno - 1
                elif report.skipped and isinstance(report.longrepr, tuple):
                    details = report.longrepr[2]
                add(name, report.outcome, report.duration * 1000, file, (line or 0) + 1, details)

    pytest.main(["-q", "-p", "no:cacheprovider", "--rootdir", ROOT, *files], plugins=[Plugin()])


def run_tests():
    files = test_files()
    if not files:
        return
    (run_pytest if importlib.util.find_spec("pytest") else run_unittest)(files)


def bench():
    import timeit

    out["runner"] = "python -m timeit"
    mod = load_or_report(FILE)
    for name, fn in list(vars(mod).items()) if mod else ():
        if not name.startswith("bench") or not inspect.isfunction(fn) or FILTER not in ("", name) or needs_arguments(fn):
            continue
        timer = timeit.Timer(fn)
        n, _ = timer.autorange()
        best = min(timer.repeat(3, n))
        file, line = location(fn)
        out["benchmarks"].append({"name": name, "file": file, "line": line, "n": n, "ns_op": best / n * 1e9})


executed, wanted = {}, {}


def project_file(name):
    if name not in wanted:
        path = os.path.abspath(name)
        ours = path.startswith(ROOT + os.sep) and path.endswith(".py") and os.path.exists(path)
        top = os.path.dirname(path)
        while ours and top != ROOT:
            ours = not os.path.exists(os.path.join(top, "pyvenv.cfg"))
            top = os.path.dirname(top)
        wanted[name] = executed.setdefault(path, set()) if ours and (not is_test_file(path) or path == FILE) else None
    return wanted[name]


def trace_lines(frame, event, arg):
    if event == "line":
        wanted[frame.f_code.co_filename].add(frame.f_lineno)
    return trace_lines


def trace(frame, event, arg):
    if project_file(frame.f_code.co_filename) is not None:
        return trace_lines


def statements(code, owner, table):
    """Collects the lines of each function; what has no name of its own belongs to its owner."""
    import types

    lines = {ln for _, _, ln in code.co_lines() if ln and ln > 0}
    if len(lines) > 1 and code.co_name != "<module>":
        lines.discard(code.co_firstlineno)
    table.setdefault(owner, [code.co_firstlineno, set()])[1].update(lines)
    for const in code.co_consts:
        if isinstance(const, types.CodeType):
            is_function = const.co_flags & inspect.CO_OPTIMIZED and not const.co_name.startswith("<")
            statements(const, const.co_qualname if is_function and hasattr(const, "co_qualname") else const.co_name if is_function else owner, table)


def cover():
    threading.settrace(trace)
    sys.settrace(trace)
    try:
        run_tests()
    finally:
        sys.settrace(None)
        threading.settrace(None)
    out["runner"] += ", traced"
    for path, hit in sorted(executed.items()):
        if not hit:
            continue
        with open(path, "rb") as f:
            table = {}
            statements(compile(f.read(), path, "exec"), "<module>", table)
        for name, (line, lines) in table.items():
            if lines:
                out["coverage"].append({"file": path, "func": name, "line": line, "stmts": len(lines), "cov": len(lines & hit),
                                        "lines": sorted(lines), "hit": sorted(lines & hit)})


sys.argv = [FILE]
sys.path[0] = os.path.dirname(FILE)
{"unit": run_tests, "bench": bench, "cover": cover}[MODE]()
with open(RESULT, "w") as f:
    json.dump(out, f)
