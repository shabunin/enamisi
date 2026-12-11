package debugger

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const pythonBdbDriver = `
import bdb, ctypes, io, json, os, pdb, sys, traceback

target = os.path.abspath(sys.argv[1])
bps_json = json.loads(sys.argv[2]) if len(sys.argv) > 2 else {}
real_in = sys.stdin
real_out = sys.stdout

captured = []
class CaptureIO(io.TextIOBase):
    def write(self, s):
        if s:
            captured.append(s)
        return len(s)
    def flush(self):
        pass

sys.stdout = CaptureIO()

def send(obj):
    real_out.write(json.dumps(obj) + "\n")
    real_out.flush()

class LivePyDbg(bdb.Bdb):
    def __init__(self):
        super().__init__()
        self.started = False

    def snapshot(self, frame, note):
        frames = []
        f = frame
        idx = 0
        while f is not None and idx < 16:
            fn = os.path.abspath(f.f_code.co_filename)
            if not fn.startswith("<") and not fn.endswith("bdb.py"):
                vs = []
                for k, v in list(f.f_locals.items())[:24]:
                    if k.startswith("__"):
                        continue
                    try:
                        r = repr(v)
                        if len(r) > 80:
                            r = r[:77] + "..."
                        vs.append({"name": k, "type": type(v).__name__, "value": r, "scope": "local"})
                    except Exception:
                        pass
                frames.append({
                    "index": idx,
                    "func": f.f_code.co_name,
                    "file": fn,
                    "line": f.f_lineno,
                    "vars": vs,
                })
                idx += 1
            f = f.f_back
        out_text = "".join(captured).rstrip("\n")
        out_lines = out_text.split("\n") if out_text else []
        top = frames[0] if frames else {"file": target, "line": 1, "func": "<module>"}
        return {
            "event": "stopped",
            "exited": False,
            "file": top["file"],
            "line": top["line"],
            "note": note,
            "stdout": out_lines,
            "frames": frames,
        }

    def user_line(self, frame):
        fn = os.path.abspath(frame.f_code.co_filename)
        if fn != target and not self.break_here(frame) and not self.started:
            return
        self.started = True
        send(self.snapshot(frame, f"python3 stopped at {frame.f_code.co_name} ({os.path.basename(fn)}:{frame.f_lineno})"))
        while True:
            line = real_in.readline()
            if not line:
                self.set_quit()
                return
            try:
                req = json.loads(line)
            except Exception:
                continue
            cmd = req.get("cmd", "")
            if cmd == "next":
                self.set_next(frame)
                return
            elif cmd == "step":
                self.set_step()
                return
            elif cmd == "out":
                self.set_return(frame)
                return
            elif cmd == "continue":
                self.set_continue()
                return
            elif cmd == "set_break":
                bp_file = os.path.abspath(req.get("file", target))
                bp_line = int(req.get("line", 0))
                bp_cond = req.get("cond") or None
                if bp_line > 0:
                    self.clear_break(bp_file, bp_line)
                    self.set_break(bp_file, bp_line, cond=bp_cond)
                send({"event": "ack"})
            elif cmd == "clear_break":
                bp_file = os.path.abspath(req.get("file", target))
                bp_line = int(req.get("line", 0))
                if bp_line > 0:
                    self.clear_break(bp_file, bp_line)
                send({"event": "ack"})
            elif cmd == "set_var":
                name = req.get("name", "").strip()
                expr = req.get("expr", "").strip()
                fidx = int(req.get("frame", 0))
                tf = frame
                cur = 0
                while tf is not None and cur < fidx:
                    tf = tf.f_back
                    cur += 1
                if tf is None:
                    tf = frame
                try:
                    val = eval(expr, tf.f_globals, tf.f_locals)
                    tf.f_locals[name] = val
                    try:
                        ctypes.pythonapi.PyFrame_LocalsToFast(ctypes.py_object(tf), ctypes.c_int(0))
                    except Exception:
                        pass
                    if tf.f_locals is tf.f_globals or name in tf.f_globals:
                        tf.f_globals[name] = val
                    send({"event": "ack", "value": repr(val)})
                except Exception as e:
                    send({"event": "ack", "note": f"err: {e}"})
            elif cmd == "eval":
                expr = req.get("expr", "")
                fidx = int(req.get("frame", 0))
                tf = frame
                cur = 0
                while tf is not None and cur < fidx:
                    tf = tf.f_back
                    cur += 1
                if tf is None:
                    tf = frame
                try:
                    val = eval(expr, tf.f_globals, tf.f_locals)
                    send({"event": "eval", "value": repr(val), "type": type(val).__name__})
                except Exception as e:
                    send({"event": "eval", "value": f"err: {e}", "type": "error"})
            elif cmd == "console":
                raw_line = req.get("line", "").strip()
                fidx = int(req.get("frame", 0))
                tf = frame
                cur = 0
                while tf is not None and cur < fidx:
                    tf = tf.f_back
                    cur += 1
                if tf is None:
                    tf = frame
                sio = io.StringIO()
                pinst = pdb.Pdb(stdin=io.StringIO(""), stdout=sio)
                pinst.reset()
                pinst.setup(tf, None)
                try:
                    pinst.onecmd(raw_line)
                    try:
                        ctypes.pythonapi.PyFrame_LocalsToFast(ctypes.py_object(tf), ctypes.c_int(0))
                    except Exception:
                        pass
                except Exception as e:
                    sio.write(f"*** {type(e).__name__}: {e}\n")
                out_str = sio.getvalue().rstrip("\r\n")
                snap = self.snapshot(frame, f"python3 stopped at {frame.f_code.co_name} ({os.path.basename(fn)}:{frame.f_lineno})")
                snap["event"] = "console"
                snap["value"] = out_str
                send(snap)
            elif cmd == "quit":
                self.set_quit()
                return

dbg = LivePyDbg()
for fp, lines in bps_json.items():
    for item in lines:
        if isinstance(item, dict):
            ln = int(item.get("line", 0))
            cond = item.get("cond") or None
            if ln > 0:
                dbg.set_break(os.path.abspath(fp), ln, cond=cond)
        else:
            dbg.set_break(os.path.abspath(fp), int(item))

try:
    with open(target, "r", encoding="utf-8") as fh:
        src = fh.read()
    code = compile(src, target, "exec")
    g = {"__name__": "__main__", "__file__": target, "__builtins__": __builtins__}
    dbg.run(code, g, g)
except bdb.BdbQuit:
    pass
except Exception as e:
    captured.append(traceback.format_exc())

out_text = "".join(captured).rstrip("\n")
send({
    "event": "exited",
    "exited": True,
    "file": target,
    "line": 1,
    "note": "python3: script exited normally",
    "stdout": out_text.split("\n") if out_text else [],
    "frames": [{"index": 0, "func": "<exited>", "file": target, "line": 1, "vars": []}],
})
`

type pythonBackend struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	scanner *bufio.Scanner
}

func (p *pythonBackend) Name() string {
	return "python3/bdb"
}

type pyEvent struct {
	Event  string   `json:"event"`
	Exited bool     `json:"exited"`
	File   string   `json:"file"`
	Line   int      `json:"line"`
	Note   string   `json:"note"`
	Stdout []string `json:"stdout"`
	Value  string   `json:"value"`
	Type   string   `json:"type"`
	Frames []struct {
		Index int    `json:"index"`
		Func  string `json:"func"`
		File  string `json:"file"`
		Line  int    `json:"line"`
		Vars  []struct {
			Name  string `json:"name"`
			Type  string `json:"type"`
			Value string `json:"value"`
			Scope string `json:"scope"`
		} `json:"vars"`
	} `json:"frames"`
}

func startPythonSession(entryFile string, breakpoints map[string]map[int]bool) (DebugBackend, DebugStep, []string, bool, error) {
	pyBin, err := resolveTool("python3")
	if err != nil {
		return nil, DebugStep{}, nil, true, fmt.Errorf("python3 not installed (run `python3` or `install-suite` in shell)")
	}

	type pyBP struct {
		Line int    `json:"line"`
		Cond string `json:"cond,omitempty"`
	}
	bpMap := make(map[string][]pyBP)
	for fp, lines := range breakpoints {
		for ln, on := range lines {
			if on && ln > 0 {
				bpMap[fp] = append(bpMap[fp], pyBP{
					Line: ln,
					Cond: lookupBreakpointCond(fp, ln),
				})
			}
		}
	}
	bpJSON, _ := json.Marshal(bpMap)

	cmd := exec.Command(pyBin, "-u", "-c", pythonBdbDriver, entryFile, string(bpJSON))
	cmd.Dir = filepath.Dir(entryFile)
	cmd.Env = os.Environ()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, DebugStep{}, nil, true, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, DebugStep{}, nil, true, err
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return nil, DebugStep{}, nil, true, err
	}

	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	p := &pythonBackend{
		cmd:     cmd,
		stdin:   stdin,
		scanner: sc,
	}

	st, out, exited, err := p.readStopEvent()
	if err != nil {
		p.Close()
		return nil, DebugStep{}, nil, true, err
	}
	return p, st, out, exited, nil
}

func (p *pythonBackend) readStopEvent() (DebugStep, []string, bool, error) {
	for p.scanner.Scan() {
		raw := strings.TrimSpace(p.scanner.Text())
		if raw == "" {
			continue
		}
		var ev pyEvent
		if err := json.Unmarshal([]byte(raw), &ev); err != nil {
			continue
		}
		if ev.Event != "stopped" && ev.Event != "exited" {
			continue
		}
		var frames []DebugFrame
		for _, f := range ev.Frames {
			var vars []DebugVariable
			for _, v := range f.Vars {
				vars = append(vars, DebugVariable{Name: v.Name, Type: v.Type, Value: v.Value, Scope: v.Scope})
			}
			frames = append(frames, DebugFrame{
				Index:    f.Index,
				FuncName: f.Func,
				FilePath: f.File,
				Line:     f.Line,
				Vars:     vars,
			})
		}
		top := DebugFrame{FilePath: ev.File, Line: ev.Line}
		if len(frames) > 0 {
			top = frames[0]
		}
		return DebugStep{
			Line:     top.Line,
			FilePath: top.FilePath,
			Note:     ev.Note,
			Frames:   frames,
			Goroutines: []DebugGoroutine{
				{ID: 1, State: "python3", FuncName: top.FuncName, FilePath: top.FilePath, Line: top.Line, Current: true},
			},
		}, ev.Stdout, ev.Exited, nil
	}
	return DebugStep{Note: "python3 debugger exited"}, nil, true, nil
}

func (p *pythonBackend) sendAckCmd(req map[string]any) error {
	payload, _ := json.Marshal(req)
	if _, err := io.WriteString(p.stdin, string(payload)+"\n"); err != nil {
		return err
	}
	for p.scanner.Scan() {
		var ev pyEvent
		if err := json.Unmarshal([]byte(p.scanner.Text()), &ev); err != nil {
			continue
		}
		if ev.Event == "ack" {
			if strings.HasPrefix(ev.Note, "err:") {
				return fmt.Errorf("%s", ev.Note)
			}
			return nil
		}
	}
	return nil
}

func (p *pythonBackend) SetBreakpoint(filePath string, line int, cond string) error {
	return p.sendAckCmd(map[string]any{
		"cmd":  "set_break",
		"file": filePath,
		"line": line,
		"cond": cond,
	})
}

func (p *pythonBackend) ClearBreakpoint(filePath string, line int) error {
	return p.sendAckCmd(map[string]any{
		"cmd":  "clear_break",
		"file": filePath,
		"line": line,
	})
}

func (p *pythonBackend) SetVariable(name, expr string, frameIdx int) error {
	return p.sendAckCmd(map[string]any{
		"cmd":   "set_var",
		"name":  name,
		"expr":  expr,
		"frame": frameIdx,
	})
}

func (p *pythonBackend) SwitchGoroutine(id int) (DebugStep, error) {
	return DebugStep{}, fmt.Errorf("python3 bdb session uses single interpreter thread")
}

func (p *pythonBackend) SetWatchpoint(expr string) error {
	return nil
}

func (p *pythonBackend) ExecConsole(rawCmd string, frameIdx int) ([]string, *DebugStep, bool, error) {
	cmd := strings.TrimSpace(rawCmd)
	if cmd == "" {
		return nil, nil, false, nil
	}
	fields := strings.Fields(cmd)
	head := strings.ToLower(fields[0])
	switch head {
	case "q", "quit", "exit":
		p.Close()
		exStep := DebugStep{
			Note:   "python3: session closed",
			Frames: []DebugFrame{{Index: 0, FuncName: "<exited>"}},
		}
		return []string{"python3/pdb session closed."}, &exStep, true, nil
	case "n", "next":
		st, _, ex, err := p.StepOver()
		return []string{st.Note}, &st, ex, err
	case "s", "step":
		st, _, ex, err := p.StepInto()
		return []string{st.Note}, &st, ex, err
	case "so", "finish", "out", "r", "return":
		st, _, ex, err := p.StepOut()
		return []string{st.Note}, &st, ex, err
	case "c", "cont", "continue":
		st, _, ex, err := p.Continue()
		return []string{st.Note}, &st, ex, err
	}
	payload, _ := json.Marshal(map[string]any{"cmd": "console", "line": cmd, "frame": frameIdx})
	if _, err := io.WriteString(p.stdin, string(payload)+"\n"); err != nil {
		return nil, nil, true, err
	}
	for p.scanner.Scan() {
		var ev pyEvent
		if err := json.Unmarshal([]byte(p.scanner.Text()), &ev); err != nil {
			continue
		}
		if ev.Event == "console" {
			var frames []DebugFrame
			for _, f := range ev.Frames {
				var vars []DebugVariable
				for _, v := range f.Vars {
					vars = append(vars, DebugVariable{Name: v.Name, Type: v.Type, Value: v.Value, Scope: v.Scope})
				}
				frames = append(frames, DebugFrame{
					Index:    f.Index,
					FuncName: f.Func,
					FilePath: f.File,
					Line:     f.Line,
					Vars:     vars,
				})
			}
			top := DebugFrame{FilePath: ev.File, Line: ev.Line}
			if len(frames) > 0 {
				top = frames[0]
			}
			step := DebugStep{
				Line:     top.Line,
				FilePath: top.FilePath,
				Note:     ev.Note,
				Frames:   frames,
				Goroutines: []DebugGoroutine{
					{ID: 1, State: "python3", FuncName: top.FuncName, FilePath: top.FilePath, Line: top.Line, Current: true},
				},
			}
			var lines []string
			if ev.Value != "" {
				lines = strings.Split(ev.Value, "\n")
			}
			return lines, &step, false, nil
		}
	}
	return nil, nil, false, nil
}

func (p *pythonBackend) sendAndWait(cmdName string) (DebugStep, []string, bool, error) {
	payload, _ := json.Marshal(map[string]any{"cmd": cmdName})
	if _, err := io.WriteString(p.stdin, string(payload)+"\n"); err != nil {
		return DebugStep{}, nil, true, err
	}
	return p.readStopEvent()
}

func (p *pythonBackend) StepOver() (DebugStep, []string, bool, error) { return p.sendAndWait("next") }
func (p *pythonBackend) StepInto() (DebugStep, []string, bool, error) { return p.sendAndWait("step") }
func (p *pythonBackend) StepOut() (DebugStep, []string, bool, error)  { return p.sendAndWait("out") }
func (p *pythonBackend) Continue() (DebugStep, []string, bool, error) {
	return p.sendAndWait("continue")
}

func (p *pythonBackend) Eval(expr string, frameIdx int) (string, string) {
	payload, _ := json.Marshal(map[string]any{"cmd": "eval", "expr": expr, "frame": frameIdx})
	if _, err := io.WriteString(p.stdin, string(payload)+"\n"); err != nil {
		return "", ""
	}
	for p.scanner.Scan() {
		var ev pyEvent
		if err := json.Unmarshal([]byte(p.scanner.Text()), &ev); err != nil {
			continue
		}
		if ev.Event == "eval" {
			return ev.Value, ev.Type
		}
	}
	return "", ""
}

func (p *pythonBackend) Close() {
	if p.stdin != nil {
		_, _ = io.WriteString(p.stdin, `{"cmd":"quit"}`+"\n")
		_ = p.stdin.Close()
	}
	if p.cmd != nil && p.cmd.Process != nil {
		_ = p.cmd.Process.Kill()
		_ = p.cmd.Wait()
	}
}
