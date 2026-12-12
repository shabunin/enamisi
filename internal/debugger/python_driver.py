"""Runs a Python program under bdb for CharmIDE.

Arguments: port to report to, secret to show there, program, function to stop in first, breakpoints.
"""
import bdb
import importlib.util
import io
import json
import os
import pdb
import signal
import socket
import sys
import traceback
import types

PORT, SECRET, TARGET, FUNCTION, BREAKPOINTS = sys.argv[1:6]
TARGET = os.path.abspath(TARGET)
link = socket.create_connection(("127.0.0.1", int(PORT))).makefile("rw", encoding="utf-8")


def send(**event):
    sys.stdout.flush()
    sys.stderr.flush()
    link.write(json.dumps(event) + "\n")
    link.flush()


def receive():
    line = link.readline()
    return json.loads(line) if line else {"cmd": "quit"}


def shorten(text, limit=80):
    return text if len(text) <= limit else text[: limit - 3] + "..."


def own(frame):
    """Tells whether a frame belongs to the debugger and not to the program."""
    return frame.f_globals is globals() or frame.f_globals is vars(bdb)


def stack(frame):
    """Lists the frames that the IDE shows, the innermost first."""
    frames = []
    while frame is not None and len(frames) < 64:
        if not own(frame) and not frame.f_code.co_filename.startswith("<"):
            frames.append(frame)
        frame = frame.f_back
    return frames


def describe(frame):
    frames = []
    for frame in stack(frame):
        variables = []
        for name, value in list(frame.f_locals.items())[:64]:
            if name.startswith("__"):
                continue
            try:
                text = shorten(repr(value))
            except Exception as e:
                text = "<%s>" % type(e).__name__
            variables.append({"name": name, "type": type(value).__name__, "value": text, "scope": "local"})
        frames.append({
            "index": len(frames), "func": frame.f_code.co_name, "file": os.path.abspath(frame.f_code.co_filename),
            "line": frame.f_lineno, "vars": variables,
        })
    return frames


class Debugger(bdb.Bdb):
    started = False

    def stop_here(self, frame):
        # A pause can begin while the debugger itself is at work.
        return not own(frame) and super().stop_here(frame)

    def user_line(self, frame):
        if not self.started:
            here = os.path.abspath(frame.f_code.co_filename) == TARGET and FUNCTION in ("", frame.f_code.co_name)
            if not here and not self.break_here(frame):
                self.set_step()
                return
            self.started = True
        self.talk(frame, "stopped at %s (%s:%d)" % (frame.f_code.co_name, os.path.basename(frame.f_code.co_filename), frame.f_lineno))

    def talk(self, frame, note):
        """Does what the IDE says until that lets the program go on."""
        send(event="stopped", note="python: " + note, frames=describe(frame))
        while True:
            req = receive()
            cmd = req["cmd"]
            frames = stack(frame) or [frame]
            chosen = frames[min(req.get("frame", 0), len(frames) - 1)]
            if cmd == "next":
                return self.set_next(frame)
            if cmd == "step":
                return self.set_step()
            if cmd == "out":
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
                        error = self.set_break(file, req["line"], cond=cond)
                    except SyntaxError as e:
                        error = "%s in the condition" % e.msg
                send(event="ack", error=error)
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
                send(event="console", value=out.getvalue().rstrip("\r\n"), note="python: " + note, frames=describe(frame))

    def go_on(self):
        """Continues, but keeps watching for breakpoints that are added while the program runs."""
        self._set_stopinfo(self.botframe, None, -1)

    @staticmethod
    def store(frame):
        if sys.version_info < (3, 13):  # f_locals is a copy there
            import ctypes

            ctypes.pythonapi.PyFrame_LocalsToFast(ctypes.py_object(frame), ctypes.c_int(0))


debugger = Debugger()
for file, lines in json.loads(BREAKPOINTS).items():
    for b in lines:
        debugger.set_break(os.path.abspath(file), b["line"], cond=b.get("cond") or None)


def pause(signum, frame):
    if debugger.started:
        while frame is not None and frame is not debugger.botframe:
            frame.f_trace = debugger.trace_dispatch
            frame = frame.f_back
        debugger.set_step()
    else:
        raise KeyboardInterrupt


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


sys.argv = [TARGET]
sys.path[0] = os.path.dirname(TARGET)
main = types.ModuleType("__main__")
main.__file__, main.__builtins__ = TARGET, __builtins__

signal.signal(signal.SIGINT, pause)
secret, end = SECRET, "the program ended normally"
link.write(secret + "\n")
link.flush()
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
    if tb is not None:
        # Let the user look around where it happened.
        debugger.talk(tb.tb_frame, "%s: %s" % (type(e).__name__, e))
send(event="exited", exited=True, note="python: " + shorten(end, 200), frames=[])
