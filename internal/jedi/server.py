"""Answers questions about Python code with Jedi: one JSON object a line in, one out.

Lines count from 1. Columns are bytes, from 0.
"""

import sys

# What is in the current directory is not to be imported: it may be a project of who knows whom.
sys.path[:] = [p for p in sys.path if p.startswith("/") or p[1:2] == ":"]

import ast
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

MAX_PROJECTS = 8
MAX_PARSO_NODES = 128
environment = jedi.InterpreterEnvironment()
projects = {}


def trim_caches():
    while len(projects) > MAX_PROJECTS:
        projects.pop(next(iter(projects)))
    for nodes in list(parso.cache.parser_cache.values()):
        while len(nodes) > MAX_PARSO_NODES:
            nodes.pop(next(iter(nodes)))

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
        if path in files:
            # What is known of the file stays: only the lines that changed are read again.
            # It was dropped and the whole file read anew for each question about a text that
            # had changed, as it has at each key: a quarter to half a second for a signature
            # in a file of 10,000 lines, and more than the editor waits in one of 30,000.
            unsaved[path] = files[path]
            jedi.Script(files[path], path=path, environment=environment)  # it is in memory now
        else:
            # On disk it may be another text: what is known of it is of the editor's.
            del unsaved[path]
            for known in parso.cache.parser_cache.values():
                for key in [k for k in known if str(k) == path]:
                    del known[key]


# --- Questions ---

MOST = 100  # completions


def to_chars(line, col):
    return len(line.encode()[:col].decode(errors="ignore"))


def to_bytes(line, col):
    return len(line[:col].encode())


def is_import(code):
    return code.lstrip().startswith(("import ", "from "))


def base_spots(node):
    """Where the classes are named that a class is declared to extend: line, column in bytes."""
    for base in node.bases:
        while isinstance(base, ast.Subscript):  # Generic[T]
            base = base.value
        if isinstance(base, ast.Name):
            yield base.lineno, base.col_offset
        elif isinstance(base, ast.Attribute):
            yield base.end_lineno, base.end_col_offset - len(base.attr.encode())


def method_of(node, name):
    for item in node.body:
        if isinstance(item, (ast.FunctionDef, ast.AsyncFunctionDef)) and item.name == name:
            return item
    return None


def general(signatures):
    """Those of the signatures of a function that are to be shown. Of a method of str the first
    is for a literal string, since Jedi 0.20: it said upper() -> LiteralString, and of
    os.path.join that it takes and returns LiteralString."""
    return [s for s in signatures if "LiteralString" not in s.to_string()] or signatures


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
        self.line = max(1, min(ask["line"], len(self.lines)))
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
        mine, other = ("posixpath", "ntpath") if os.name == "posix" else ("ntpath", "posixpath")
        found.sort(key=lambda p: os.path.basename(p["path"]) == other + ".py")
        if found and os.path.basename(found[0]["path"]) == other + ".py":
            # Jedi 0.20 names only that of Windows, on any system: the same name is looked
            # for in the module that os.path is here.
            src = "import %s\n%s.%s" % (mine, mine, found[0]["name"])
            here = jedi.Script(src, project=self.project, environment=environment).goto(
                2, len(mine) + 1, follow_imports=True, follow_builtin_imports=True)
            found = [p for p in map(self.place, here) if p and os.path.basename(p["path"]) == mine + ".py"] + found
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
            signatures = [word + s.to_string() for s in general(name.get_signatures())[:4]]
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
        best = general(found)[0]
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
                        detail = general(signatures)[0].to_string().removeprefix(c.name)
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

    # --- Classes ---

    def text(self, path):
        if path == self.path:
            return "\n".join(self.lines)
        if path in unsaved:
            return unsaved[path]
        try:
            with open(path, encoding="utf-8", errors="replace") as f:
                return f.read()
        except OSError:
            return ""

    def script_of(self, path):
        if path == self.path:
            return self.script
        if path not in self.scripts:
            self.scripts[path] = self.open(path, unsaved.get(path))
        return self.scripts[path]

    def nodes(self, path):
        """The classes of a file by line, or none if it cannot be read."""
        if path not in self.trees:
            try:
                tree = ast.parse(self.text(path))
                self.trees[path] = {n.lineno: n for n in ast.walk(tree) if isinstance(n, ast.ClassDef)}
            except (SyntaxError, ValueError, RecursionError):
                self.trees[path] = {}
        return self.trees[path]

    def bases(self, path, line):
        """The classes that the class at a line of a file is declared to extend."""
        node = self.nodes(path).get(line)
        if node is None:
            return []
        script, lines, out = self.script_of(path), self.text(path).split("\n"), []
        for at, col in base_spots(node):
            # What it stands for, should it be another name of a class.
            for name in script.infer(at, to_chars(lines[at - 1], col)):
                if name.type == "class":
                    out.append(name)
                    break
        return out

    def extending(self, path, line, col):
        """The classes that are declared to extend the class named at a place: path and node."""
        refs = list(self.script_of(path).get_references(line, col, include_builtins=False))
        # One that is imported under another name is extended under that name.
        for ref in list(refs):
            code = ref.get_line_code()
            other = re.search(r"\b%s\s+as\s+(\w+)" % re.escape(ref.name), code)
            if other and is_import(code) and ref.module_path is not None:
                try:
                    refs += self.script_of(str(ref.module_path)).get_references(ref.line, other.start(1), scope="file")
                except Exception:
                    pass  # an older Jedi looks nowhere but in the whole project
        found = {}
        for ref in refs:
            if ref.module_path is None or ref.line is None:
                continue
            where = str(ref.module_path)
            lines = self.text(where).split("\n")
            if ref.line > len(lines):
                continue
            spot = (ref.line, to_bytes(lines[ref.line - 1], ref.column))
            for node in self.nodes(where).values():
                if spot in base_spots(node):
                    found[(where, node.lineno)] = node
        return [(where, found[(where, at)]) for where, at in sorted(found)]

    def class_place(self, path, node, depth):
        lines = self.text(path).split("\n")
        code = lines[node.lineno - 1]
        named = re.search(r"\bclass\s+", code)
        col = named.end() if named else 0
        return dict(name=node.name, kind="class", path=path, line=node.lineno, col=to_bytes(code, col),
                    preview=code.strip(), depth=depth), col

    def with_method(self, place, method):
        """Notes where a class has a method of a name, if it has one."""
        node = self.nodes(place["path"]).get(place["line"]) if method else None
        item = method_of(node, method) if node is not None else None
        if item is not None:
            code = self.text(place["path"]).split("\n")[item.lineno - 1]
            named = re.search(r"\bdef\s+", code)
            place["method_line"], place["method_col"] = item.lineno, to_bytes(code, named.end() if named else 0)
        return place

    def classes(self):
        """The classes that the one at the cursor extends, and those that extend it: each with how
        far it is. At a method, they say where they have one of its name."""
        self.scripts, self.trees = {}, {}
        col = self.col
        declared = re.match(r"\s*(class|(async\s+)?def)\s+", self.lines[self.line - 1])
        if declared and col < declared.end():
            col = declared.end()
        target, method = None, ""
        names = []
        if declared:
            # The one that is declared here: of a method, Jedi would go to the one it overrides.
            names = [n for n in self.script.get_names(all_scopes=True, definitions=True)
                     if n.line == self.line and n.column <= col <= n.column + len(n.name)]
        for name in names or self.script.goto(self.line, col, follow_imports=True):
            if name.type == "class":
                target = name
            elif name.type == "function":
                try:
                    owner = name.parent()
                except Exception:
                    owner = None
                if owner is not None and owner.type == "class":
                    target, method = owner, name.name
            if target is not None:
                break
        where = self.place(target) if target is not None else None
        if where is None or target.line is None:
            return None

        seen = {(where["path"], where["line"])}
        supers, subs = [], []

        def up(path, line, depth):
            for base in self.bases(path, line):
                place = self.place(base, depth=depth)
                if place is None or base.name == "object" or (place["path"], place["line"]) in seen:
                    continue
                seen.add((place["path"], place["line"]))
                supers.append(self.with_method(place, method))
                if depth < 30:
                    up(place["path"], place["line"], depth + 1)

        def down(path, line, col, depth):
            for sub_path, node in self.extending(path, line, col):
                if (sub_path, node.lineno) in seen or len(subs) >= 500:
                    continue
                seen.add((sub_path, node.lineno))
                place, sub_col = self.class_place(sub_path, node, depth)
                subs.append(self.with_method(place, method))
                if depth < 30:
                    down(sub_path, node.lineno, sub_col, depth + 1)

        up(where["path"], where["line"], 1)
        down(where["path"], target.line, target.column, 1)
        return dict(target=where, method=method, supers=supers, subs=subs)

    def warm(self):
        """Reads what the file imports, so that the first answer takes no longer than others."""
        until = time.time() + 5
        for name in self.script.get_names(all_scopes=True, references=True):
            if time.time() > until:
                break
            if is_import(name.get_line_code()):
                name.infer()
        return True


ASKED = {"definition", "type_definition", "references", "hover", "signature", "complete", "calls", "classes", "warm"}

reply({"version": jedi.__version__})
for request in sys.stdin.buffer:
    try:
        ask = json.loads(request)
        if ask["do"] not in ASKED:
            raise ValueError(ask["do"])
        reply({"result": getattr(Question(ask), ask["do"])()})
    except Exception as err:
        reply({"error": f"{type(err).__name__}: {err}"})
    trim_caches()
