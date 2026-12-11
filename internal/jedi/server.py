"""Answers questions about Python code with Jedi: one JSON object a line in, one out.

Lines count from 1. Columns are bytes, from 0.
"""

import sys

# What is in the current directory is not to be imported: it may be a project of who knows whom.
sys.path[:] = [p for p in sys.path if p.startswith("/") or p[1:2] == ":"]

import json
import os
import re
import time

replies, sys.stdout = sys.stdout, sys.stderr


def reply(what):
    replies.write(json.dumps(what) + "\n")
    replies.flush()


try:
    import jedi
    import jedi.settings
    import parso.cache
    import parso.file_io
except ImportError:
    reply({"missing": True})
    sys.exit(0)

jedi.settings.auto_import_modules = []
# Nothing is kept on disk: what is written there half, when this is ended, would be read for good.
parso.cache._save_to_file_system = lambda *args, **more: None
parso.cache._load_from_file_system = lambda *args, **more: None
try:
    # It looks for references in no more than so many files.
    import jedi.inference.references

    jedi.inference.references._OPENED_FILE_LIMIT = 10000
    jedi.inference.references._PARSED_FILE_LIMIT = 1000
except (ImportError, AttributeError):
    pass

environment = jedi.InterpreterEnvironment()
projects = {}

# --- Files that were not saved ---

unsaved = {}
read_from_disk = parso.file_io.FileIO.read


def read_file(file_io):
    src = unsaved.get(str(file_io.path))
    return read_from_disk(file_io) if src is None else src


parso.file_io.FileIO.read = read_file


def take(files):
    """Has Jedi see files as they are in the editor, and the others as they are on disk."""
    for path in set(unsaved) | set(files):
        if unsaved.get(path) == files.get(path):
            continue
        for known in parso.cache.parser_cache.values():
            for key in [k for k in known if str(k) == path]:
                del known[key]
        if path in files:
            unsaved[path] = files[path]
            jedi.Script(files[path], path=path, environment=environment)  # it is in memory now
        else:
            del unsaved[path]


# --- Questions ---

MOST = 100  # completions


def to_chars(line, col):
    return len(line.encode()[:col].decode(errors="ignore"))


def to_bytes(line, col):
    return len(line[:col].encode())


def is_import(code):
    return code.lstrip().startswith(("import ", "from "))


class Question:
    def __init__(self, ask):
        self.path = ask["path"]
        take(ask.get("unsaved") or {})
        key = (ask["root"], tuple(ask.get("extra") or ()))
        if key not in projects:
            projects[key] = jedi.Project(key[0], added_sys_path=key[1])
        self.project = projects[key]
        self.script = self.open(self.path, ask["src"])
        self.lines = ask["src"].split("\n")
        self.line = min(ask["line"], len(self.lines))
        self.col = to_chars(self.lines[self.line - 1], ask["col"])

    def open(self, path, src=None):
        return jedi.Script(src, path=path, project=self.project, environment=environment)

    # --- Places ---

    def place(self, name, **more):
        """A name as somewhere to go to, or None if it is in no file."""
        path, line, col = name.module_path, name.line, name.column
        if path is None or name.type == "keyword":
            return None
        code = ""
        if line is None:
            line, col = 1, 0
        elif str(path) == self.path and line <= len(self.lines):
            code = self.lines[line - 1]
        else:
            code = name.get_line_code()
        return dict(name=name.name, kind=name.type, path=str(path), line=line,
                    col=to_bytes(code, col), preview=code.strip(), **more)

    def places(self, names):
        found = [p for p in map(self.place, names) if p]
        # os.path is one of two modules, of which Jedi does not say which.
        other = "ntpath.py" if os.name == "posix" else "posixpath.py"
        found.sort(key=lambda p: os.path.basename(p["path"]) == other)
        return found

    def definition(self):
        return self.places(self.script.goto(self.line, self.col, follow_imports=True, follow_builtin_imports=True))

    def type_definition(self):
        return self.places(self.script.infer(self.line, self.col))

    def references(self):
        out = []
        for name in self.script.get_references(self.line, self.col, include_builtins=False):
            place = self.place(name)
            if place:
                function = self.function(name)
                place["func"] = function[0] if function else ""
                place["decl"] = name.is_definition() and not is_import(place["preview"])
                out.append(place)
        return out

    def function(self, name):
        """The function that a name is in, with its class, and its line. None if it is in none."""
        try:
            parent = name.parent()
            while parent is not None and parent.type not in ("function", "module"):
                parent = parent.parent()
            if parent is None or parent.type != "function":
                return None
            owner = parent.parent()
        except Exception:
            return None  # Jedi does not know of all names what they are in
        prefix = owner.name + "." if owner is not None and owner.type == "class" else ""
        return prefix + parent.name, parent.line

    # --- What it is ---

    def hover(self):
        names = self.script.help(self.line, self.col)
        if not names:
            return None
        name = names[0]
        where = self.place(name) or dict(path="", line=0, col=0)
        return dict(where, name=name.name, kind=name.type, module=name.module_name or "",
                    signature=self.describe(name), doc=name.docstring(raw=True))

    def describe(self, name):
        if name.type in ("function", "class"):
            word = "class " if name.type == "class" else "def "
            signatures = [word + s.to_string() for s in name.get_signatures()[:4]]
            return "\n".join(dict.fromkeys(signatures)) or word + name.name
        if name.type in ("module", "namespace", "keyword"):
            return name.type + " " + name.name
        types = self.types(self.script.infer(self.line, self.col) or name.infer())
        return name.name + (": " + types if types else "")

    def types(self, found):
        out = []
        for t in found:
            if t.type == "instance":
                out.append(t.name)
            elif t.type == "class":
                out.append("type[" + t.name + "]")
            else:
                out.append(t.type)
        return " | ".join(list(dict.fromkeys(out))[:4])

    def signature(self):
        found = self.script.get_signatures(self.line, self.col)
        if not found:
            return None
        best = found[0]
        return dict(label=best.to_string(), params=[p.to_string() for p in best.params],
                    index=-1 if best.index is None else best.index, doc=best.docstring(raw=True))

    def complete(self):
        found = self.script.complete(self.line, self.col)
        before = self.lines[self.line - 1][:self.col]
        if not found:
            return []
        typed = found[0].get_completion_prefix_length()
        if not before[len(before) - typed:].startswith("_"):
            found = [c for c in found if not c.name.startswith("_")] or found
        # What is in this file is sooner meant than what is in all.
        rank = {self.path: 0}
        found.sort(key=lambda c: rank.get(str(c.module_path), 2 if c.module_name == "builtins" else 1))
        out, until = [], time.time() + 0.06
        for c in found[:MOST]:
            detail = ""
            if c.type == "function":
                detail = "()"
                if time.time() < until:
                    signatures = c.get_signatures()
                    if signatures:
                        detail = signatures[0].to_string().removeprefix(c.name)
            elif c.type in ("statement", "param", "instance", "property"):
                if time.time() < until:
                    detail = self.types(c.infer())
            else:
                detail = c.type
            prefix = before[len(before) - c.get_completion_prefix_length():]
            out.append(dict(name=c.name_with_symbols, kind=c.type, detail=detail, typed=len(prefix.encode())))
        return out

    # --- Calls ---

    def calls(self):
        target = None
        col = self.col
        declared = re.match(r"\s*(async\s+)?def\s+", self.lines[self.line - 1])
        if declared and col < declared.end():
            col = declared.end()
        for name in self.script.goto(self.line, col, follow_imports=True):
            if name.type == "function":
                target = name
                break
        if target is None:
            target = self.script.get_context(self.line, col)
            while target is not None and target.type not in ("function", "module"):
                target = target.parent()
            if target is None or target.type != "function":
                return None
        where = self.place(target)
        if where is None:
            return None
        script = self.script
        if where["path"] != self.path:
            script = self.open(where["path"], unsaved.get(where["path"]))

        callers = []
        for name in script.get_references(target.line, target.column, include_builtins=False):
            place = self.place(name)
            if not place or name.is_definition() or is_import(place["preview"]):
                continue
            function = self.function(name)
            place["func"], place["func_line"] = function or (os.path.basename(place["path"]), place["line"])
            callers.append(place)

        callees, seen = [], set()
        first, last = target.get_definition_start_position(), target.get_definition_end_position()
        for name in script.get_names(all_scopes=True, definitions=False, references=True):
            if not first or not last or not (target.line, target.column) < (name.line, name.column) < last:
                continue
            if not name.get_line_code()[name.column + len(name.name):].lstrip().startswith("("):
                continue
            for callee in name.goto(follow_imports=True, follow_builtin_imports=True):
                place = self.place(callee)
                if place and callee.type in ("function", "class") and (place["path"], place["line"]) not in seen:
                    seen.add((place["path"], place["line"]))
                    place["func"] = callee.name
                    callees.append(place)
        return dict(target=where, callers=callers, callees=callees)

    def warm(self):
        """Reads what the file imports, so that the first answer takes no longer than others."""
        until = time.time() + 5
        for name in self.script.get_names(all_scopes=True, references=True):
            if time.time() > until:
                break
            if is_import(name.get_line_code()):
                name.infer()
        return True


ASKED = {"definition", "type_definition", "references", "hover", "signature", "complete", "calls", "warm"}

reply({"version": jedi.__version__})
for request in sys.stdin.buffer:
    ask = json.loads(request)
    try:
        if ask["do"] not in ASKED:
            raise ValueError(ask["do"])
        reply({"result": getattr(Question(ask), ask["do"])()})
    except Exception as err:
        reply({"error": f"{type(err).__name__}: {err}"})
