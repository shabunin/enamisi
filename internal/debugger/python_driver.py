"""Runs a Python program under bdb for Enamisi.

Its one argument says what to do, as JSON: the port to report to and the secret to show there, the
program and what it is started with, the function to stop in first, the breakpoints, the directory
of the project, and whether to stop where an exception is raised.
"""
import _thread
import bdb
import importlib.util
import io
import json
import os
import pdb
import signal
import socket
import sys
import threading
import traceback
import types

SETUP = json.loads(os.environ.pop("ENAMISI_PY_DEBUG_SETUP"))
TARGET = os.path.abspath(SETUP["target"])
FUNCTION = SETUP.get("function") or ""
ROOT = os.path.abspath(SETUP.get("root") or os.path.dirname(TARGET))
MOST = 100  # parts of a value that are shown
link = socket.create_connection(("127.0.0.1", SETUP["port"])).makefile("rw", encoding="utf-8")


def send(**event):
    sys.stdout.flush()
    sys.stderr.flush()
    link.write(json.dumps(event) + "\n")
    link.flush()


def receive():
    line = link.readline()
    return json.loads(line) if line else {"cmd": "quit"}


def shorten(text, limit=120):
    return text if len(text) <= limit else text[: limit - 3] + "..."


def show(value, limit=120):
    try:
        return shorten(repr(value), limit)
    except Exception as e:
        return "<%s>" % type(e).__name__


def own(frame):
    """Tells whether a frame belongs to the debugger and not to the program."""
    return frame.f_globals is globals() or frame.f_globals is vars(bdb)


def mine(frame):
    """Tells whether a frame runs code of the project, and not of a library."""
    file = os.path.abspath(frame.f_code.co_filename)
    return file.startswith(ROOT + os.sep) and "site-packages" not in file


def stack(frame):
    """Lists the frames that the IDE shows, the innermost first."""
    frames = []
    while frame is not None and len(frames) < 64:
        if not own(frame) and not frame.f_code.co_filename.startswith("<"):
            frames.append(frame)
        frame = frame.f_back
    return frames


SIMPLE = (int, float, complex, bool, str, bytes, type(None))
NAMED = (types.ModuleType, types.FunctionType, types.BuiltinFunctionType, types.MethodType, type)


def fields(value):
    """Lists the names of what an object keeps in itself."""
    if isinstance(value, NAMED):
        return []
    names = list(getattr(value, "__dict__", None) or ())
    for cls in type(value).__mro__:
        slots = cls.__dict__.get("__slots__", ())
        for name in (slots,) if isinstance(slots, str) else slots:
            if name not in names and hasattr(value, name):
                names.append(name)
    return [n for n in names if isinstance(n, str) and not n.startswith("__")]


def holds(value):
    """Tells whether a value has parts to show."""
    if isinstance(value, SIMPLE):
        return False
    if isinstance(value, (list, tuple, dict, set, frozenset)):
        return len(value) > 0
    return bool(fields(value))


def parts(value, expr):
    """Lists what a value holds: the name of each part, the part, and the expression that gives it."""
    if isinstance(value, dict):
        for key, item in value.items():
            yield "[%s]" % show(key, 40), item, "(%s)[%r]" % (expr, key) if isinstance(key, SIMPLE) else ""
    elif isinstance(value, (list, tuple)):
        for i, item in enumerate(value):
            yield "[%d]" % i, item, "(%s)[%d]" % (expr, i)
    elif isinstance(value, (set, frozenset)):
        for i, item in enumerate(value):
            yield "{%d}" % i, item, ""
    else:
        for name in fields(value):
            try:
                yield name, getattr(value, name), "(%s).%s" % (expr, name)
            except Exception as e:
                yield name, "<%s>" % type(e).__name__, ""


def tell(name, value, scope, expr):
    """Describes a value: lazy says that it has parts, which the IDE asks for by the expression."""
    text = show(value)
    if text.endswith("...") and isinstance(value, (list, tuple, dict, set, frozenset, str, bytes)):
        text = "len %d %s" % (len(value), text)
    return {"name": name, "type": type(value).__name__, "value": text, "scope": scope, "expr": expr,
            "lazy": bool(expr) and holds(value)}


def inside(value, expr):
    """Describes the parts of a value."""
    told = []
    for name, item, how in parts(value, expr):
        if len(told) == MOST:
            told.append({"name": "…", "type": "", "value": "more, not read", "scope": "elem"})
            break
        told.append(tell(name, item, "field" if isinstance(name, str) and name[:1] not in "[{" else "elem", how))
    return told


def describe(frame):
    frames = []
    for frame in stack(frame):
        variables, module = [], frame.f_locals is frame.f_globals
        for name, value in list(frame.f_locals.items())[:MOST]:
            if name.startswith("__") or module and isinstance(value, NAMED):
                continue
            variables.append(tell(name, value, "global" if module else "local", name))
        if not module:
            # Of what the module holds, a function shows what it names itself.
            for name in frame.f_code.co_names:
                value = frame.f_globals.get(name, send)
                if value is not send and name not in frame.f_locals and not isinstance(value, NAMED):
                    variables.append(tell(name, value, "global", name))
        frames.append({
            "index": len(frames), "func": frame.f_code.co_name, "file": os.path.abspath(frame.f_code.co_filename),
            "line": frame.f_lineno, "vars": variables,
        })
    return frames


def threads():
    """Lists the threads of the program, and where each is."""
    frames, here, told = sys._current_frames(), threading.get_ident(), []
    for t in threading.enumerate():
        at = stack(frames.get(t.ident))
        at = [f for f in at if mine(f)] or at  # where it is in the project's code, if it is in any
        told.append({
            "id": t.native_id or 0, "name": t.name, "current": t.ident == here,
            "func": at[0].f_code.co_name if at else "", "file": os.path.abspath(at[0].f_code.co_filename) if at else "",
            "line": at[0].f_lineno if at else 0,
        })
    return told


CODE = {}  # file -> its time of change, and the lines of it that have code


def has_code(file, line):
    """Tells whether a line of a file has code to stop at. If that cannot be told, it says yes."""
    try:
        changed = os.path.getmtime(file)
        if CODE.get(file, (None, None))[0] != changed:
            with open(file, "rb") as f:
                todo, lines = [compile(f.read(), file, "exec")], set()
            while todo:
                code = todo.pop()
                lines.update(at for _, _, at in code.co_lines() if at)
                todo.extend(c for c in code.co_consts if isinstance(c, types.CodeType))
            CODE[file] = changed, lines
        return line in CODE[file][1]
    except (OSError, SyntaxError, ValueError):
        return True


class Debugger(bdb.Bdb):
    started = False
    turn = threading.RLock()  # one thread at a time talks to the IDE
    stepping = None  # the thread that a step is to stop in
    leaving = None  # the frame that a step out leaves
    returned = ""  # what that frame returned
    catching = bool(SETUP.get("catch"))
    caught = None  # the exception that was shown last

    def stop_here(self, frame):
        # A pause can begin while the debugger itself is at work.
        if own(frame) or self.stepping not in (None, threading.get_ident()):
            return False
        return super().stop_here(frame)

    def break_anywhere(self, frame):
        # An exception is seen where it is raised only in code that is followed line by line.
        return super().break_anywhere(frame) or self.catching and mine(frame)

    def user_line(self, frame):
        if not self.started:
            here = os.path.abspath(frame.f_code.co_filename) == TARGET and FUNCTION in ("", frame.f_code.co_name)
            if not here and not self.break_here(frame):
                self.set_step()
                return
            self.started = True
        note = "stopped at %s (%s:%d)" % (frame.f_code.co_name, os.path.basename(frame.f_code.co_filename), frame.f_lineno)
        if self.returned:
            note, self.returned = note + " · " + self.returned, ""
        self.talk(frame, note)

    def user_return(self, frame, value):
        if frame is self.leaving:
            self.leaving, self.returned = None, "%s returned %s" % (frame.f_code.co_name, show(value, 80))

    def dispatch_exception(self, frame, arg):
        if self.catching and self.started and arg[1] is not self.caught and mine(frame) and not own(frame) \
                and not issubclass(arg[0], (StopIteration, GeneratorExit)):
            deeper = arg[2].tb_next if arg[2] is not None else None
            while deeper is not None and not mine(deeper.tb_frame):
                deeper = deeper.tb_next
            if deeper is None:  # no frame of the project has seen it before this one
                self.caught = arg[1]
                self.talk(frame, "%s raised: %s" % (arg[0].__name__, shorten(str(arg[1]), 200)))
                return self.trace_dispatch
        return super().dispatch_exception(frame, arg)

    def talk(self, frame, note):
        """Does what the IDE says until that lets the program go on."""
        with self.turn:
            return self.listen(frame, note)

    def listen(self, frame, note):
        view = frame  # the innermost frame of the thread that is shown
        send(event="stopped", note="python: " + note, frames=describe(frame), threads=threads())
        while True:
            req = receive()
            cmd = req["cmd"]
            frames = stack(view) or [view]
            chosen = frames[min(req.get("frame", 0), len(frames) - 1)]
            if cmd in ("next", "step", "out"):
                self.stepping = threading.get_ident()
                if cmd == "next":
                    return self.set_next(frame)
                if cmd == "step":
                    return self.set_step()
                self.leaving = frame
                return self.set_return(frame)
            if cmd == "continue":
                return self.go_on()
            if cmd == "quit":
                return self.set_quit()
            if cmd in ("set_break", "clear_break"):
                file = os.path.abspath(req["file"])
                self.clear_break(file, req["line"])
                error = None
                if cmd == "set_break":
                    cond = req.get("cond") or None
                    try:
                        compile(cond or "0", "<condition>", "eval")
                        if os.path.exists(file) and not has_code(file, req["line"]):
                            error = "nothing runs at line %d" % req["line"]
                        else:
                            error = self.set_break(file, req["line"], cond=cond)
                    except SyntaxError as e:
                        error = "%s in the condition" % e.msg
                send(event="ack", error=error)
            elif cmd == "catch":
                self.catching = bool(req.get("on"))
                send(event="ack")
            elif cmd == "set_var":
                try:
                    exec("%s = %s" % (req["name"], req["expr"]), chosen.f_globals, chosen.f_locals)
                    self.store(chosen)
                    send(event="ack")
                except Exception as e:
                    send(event="ack", error="%s: %s" % (type(e).__name__, e))
            elif cmd == "eval":
                try:
                    value = eval(req["expr"], chosen.f_globals, chosen.f_locals)
                    send(event="eval", value=repr(value), type=type(value).__name__)
                except Exception as e:
                    send(event="eval", value="err: %s" % e, type="error")
            elif cmd == "children":
                try:
                    send(event="children", vars=inside(eval(req["expr"], chosen.f_globals, chosen.f_locals), req["expr"]))
                except Exception as e:
                    send(event="children", error="%s: %s" % (type(e).__name__, e))
            elif cmd == "thread":
                thread = next((t for t in threading.enumerate() if t.native_id == req.get("id")), None)
                at = sys._current_frames().get(thread.ident) if thread else None
                if thread is None or not stack(at):
                    send(event="thread", error="no such thread, or it runs no code that could be shown")
                    continue
                view = frame
                if thread.ident != threading.get_ident():
                    view = at
                    while view is not None and not mine(view):  # it waits in a library: show who waits
                        view = view.f_back
                    view = view or at
                told = threads()
                for t in told:
                    t["current"] = t["id"] == thread.native_id
                send(event="thread", note="python: thread %s" % thread.name, frames=describe(view), threads=told)
            elif cmd == "console":
                out = io.StringIO()
                shell = pdb.Pdb(stdin=io.StringIO(), stdout=out)
                shell.reset()
                shell.setup(chosen, None)
                try:
                    shell.onecmd(req["line"])
                    self.store(chosen)
                except Exception as e:
                    out.write("*** %s: %s\n" % (type(e).__name__, e))
                send(event="console", value=out.getvalue().rstrip("\r\n"), note="python: " + note, frames=describe(view),
                     threads=threads())

    def go_on(self):
        """Continues, but keeps watching for breakpoints that are added while the program runs."""
        self.stepping = None
        self._set_stopinfo(self.botframe, None, -1)

    @staticmethod
    def store(frame):
        if sys.version_info < (3, 13):  # f_locals is a copy there
            import ctypes

            ctypes.pythonapi.PyFrame_LocalsToFast(ctypes.py_object(frame), ctypes.c_int(0))


debugger = Debugger()
for file, lines in SETUP.get("breakpoints", {}).items():
    for b in lines:
        if has_code(os.path.abspath(file), b["line"]):
            debugger.set_break(os.path.abspath(file), b["line"], cond=b.get("cond") or None)


def pause(signum, frame):
    if debugger.started:
        while frame is not None and frame is not debugger.botframe:
            frame.f_trace = debugger.trace_dispatch
            frame = frame.f_back
        debugger.stepping = None
        debugger.set_step()
    else:
        raise KeyboardInterrupt


def wait_for_pause(ask):
    """Pauses the program whenever the IDE asks for it, where there is no signal for that."""
    while ask.recv(1):
        signal.raise_signal(signal.SIGINT)


def run_test():
    """Runs one test function; returns whether it passed."""
    if importlib.util.find_spec("pytest"):
        import pytest

        return pytest.main(["-q", "-s", "-p", "no:cacheprovider", TARGET, "-k", FUNCTION]) == 0
    import unittest

    name = os.path.splitext(os.path.basename(TARGET))[0]
    module = importlib.import_module(name)
    function = getattr(module, FUNCTION, None)
    if function is not None:
        function()
        return True
    suite = unittest.TestSuite()
    for value in list(vars(module).values()):
        if isinstance(value, type) and issubclass(value, unittest.TestCase) and hasattr(value, FUNCTION):
            suite.addTest(value(FUNCTION))
    return unittest.TextTestRunner().run(suite).wasSuccessful()


sys.argv = [TARGET] + list(SETUP.get("args") or ())
sys.path[0] = os.path.dirname(TARGET)
main = types.ModuleType("__main__")
main.__file__, main.__builtins__ = TARGET, __builtins__

signal.signal(signal.SIGINT, pause)
threading.settrace(debugger.trace_dispatch)  # the threads that the program starts are followed too
link.write(SETUP["secret"] + "\n")
link.flush()
if os.name == "nt":
    ask = socket.create_connection(("127.0.0.1", SETUP["port"]))
    ask.sendall((SETUP["secret"] + "\n").encode())
    _thread.start_new_thread(wait_for_pause, (ask,))  # which is not one of the program's threads to show
end = "the program ended normally"
try:
    if FUNCTION:
        if not debugger.runcall(run_test):
            end = "the test failed"
    else:
        with open(TARGET, "rb") as f:
            code = compile(f.read(), TARGET, "exec")
        sys.modules["__main__"] = main
        debugger.run(code, main.__dict__)
except bdb.BdbQuit:
    end = "stopped"
except SystemExit as e:
    end = "the program exited with %s" % (e.code or 0)
except BaseException as e:
    end = "the program ended with %s: %s" % (type(e).__name__, e)
    traceback.print_exc()
    tb = e.__traceback__
    while tb is not None and tb.tb_next is not None:
        tb = tb.tb_next
    sys.settrace(None)
    threading.settrace(None)
    if tb is not None:
        # Let the user look around where it happened.
        debugger.talk(tb.tb_frame, "%s: %s" % (type(e).__name__, e))
send(event="exited", exited=True, note="python: " + shorten(end, 200), frames=[])
