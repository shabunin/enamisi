"""Runs a Python program for CharmIDE and measures the time of every call, or its memory.

Arguments: result file, what to measure (time, heap), program.
"""
import json
import os
import sys
import threading
import traceback
import types
from time import perf_counter_ns

RESULT, WHAT, FILE = sys.argv[1:4]
nodes = []  # [parent, name, file, line, value]
kids = {}  # (parent, key) -> node
lock = threading.Lock()


def child(parent, key, name, file="", line=0):
    with lock:
        n = kids.get((parent, key))
        if n is None:
            n = kids[parent, key] = len(nodes)
            nodes.append([parent, name, file, line, 0])
        return n


def profiler():
    """A sys.setprofile function for one thread."""
    stack = [-1]
    last = perf_counter_ns()

    def prof(frame, event, arg):
        nonlocal last
        now = perf_counter_ns()
        top = stack[-1]
        if top >= 0:
            with lock:
                nodes[top][4] += now - last
        if event == "call":
            code = frame.f_code
            if code.co_filename.startswith("<frozen importlib"):
                stack.append(top)  # the import machinery only clutters the picture
            else:
                stack.append(child(top, code, getattr(code, "co_qualname", code.co_name), code.co_filename, code.co_firstlineno))
        elif event == "c_call":
            mod = getattr(arg, "__module__", None)
            name = getattr(arg, "__qualname__", arg.__name__)
            stack.append(child(top, name, name if mod in (None, "builtins") else mod + "." + name))
        elif len(stack) > 1:
            stack.pop()
        last = perf_counter_ns()

    return prof


def start_thread(frame, event, arg):
    prof = profiler()
    sys.setprofile(prof)
    prof(frame, event, arg)


def run():
    with open(FILE, "rb") as f:
        code = compile(f.read(), FILE, "exec")
    main = types.ModuleType("__main__")
    main.__file__, main.__builtins__ = FILE, __builtins__
    sys.modules["__main__"] = main
    sys.argv, sys.path[0] = [FILE], os.path.dirname(os.path.abspath(FILE))
    note = ""
    try:
        if WHAT == "time":
            threading.setprofile(start_thread)
            sys.setprofile(profiler())
        exec(code, main.__dict__)
    except SystemExit as e:
        if e.code:
            note = "the program exited with %s" % e.code
    except BaseException as e:
        sys.setprofile(None)
        traceback.print_exc()
        note = "the program ended with %s" % type(e).__name__
    finally:
        sys.setprofile(None)
        threading.setprofile(None)
    return note, main


if WHAT == "time":
    note, _ = run()
else:
    import tracemalloc

    tracemalloc.start(32)
    note, keep = run()
    peak = tracemalloc.get_traced_memory()[1]
    snapshot = tracemalloc.take_snapshot()
    tracemalloc.stop()
    note = ", ".join(filter(None, ["peak %.1f KB" % (peak / 1024), note]))
    for stat in snapshot.statistics("traceback"):
        n = -1
        for fr in stat.traceback:
            if fr.filename != "<string>" and not fr.filename.startswith("<frozen importlib"):
                name = "%s:%d" % (os.path.basename(fr.filename), fr.lineno)
                n = child(n, (fr.filename, fr.lineno), name, fr.filename, fr.lineno)
        if n >= 0:
            nodes[n][4] += stat.size

with open(RESULT, "w") as f:
    json.dump({"note": note, "nodes": [dict(zip(("parent", "name", "file", "line", "value"), n)) for n in nodes]}, f)
