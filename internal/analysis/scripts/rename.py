"""Renames a Python name everywhere that it means the same thing.

Reads {files: {path: source}, root, file, line, col, old, new} as JSON, with the line counted from 1
and the column in UTF-8 bytes from 0. Writes {files: {path: new source}, count, left: [places]} or
{error}.
"""
import ast
import builtins
import io
import json
import keyword
import os
import sys
import tokenize

req = json.load(sys.stdin)
ROOT, FILE, OLD, NEW = req["root"], req["file"], req["old"], req["new"]
SOURCES = req["files"]
FUNCTIONS = (ast.FunctionDef, ast.AsyncFunctionDef)
COMPREHENSIONS = (ast.ListComp, ast.SetComp, ast.DictComp, ast.GeneratorExp)


class Refused(Exception):
    pass


class Scope:
    def __init__(self, module, kind, parent, node=None):
        self.module, self.kind, self.parent, self.node = module, kind, parent, node
        self.names, self.outer = {}, {}  # names bound here: what binds them; names declared global or nonlocal
        self.number = len(module.scopes)
        module.scopes.append(self)

    def find(self, name):
        """Returns the scope that a name belongs to when it is used in this one, or None."""
        s = self
        if s.outer.get(name) == "global":
            return s.module.scopes[0]
        if s.outer.get(name) == "nonlocal":
            s = s.parent
            while s and (s.kind == "class" or name not in s.names or name in s.outer):
                s = s.parent
            return s
        while s:
            if name in s.names and (s is self or s.kind != "class"):
                return s.find(name) if s is not self and name in s.outer else s
            s = s.parent
        return None


class Use:
    """A place where a name stands. How is name, attribute or keyword."""

    def __init__(self, module, how, name, line, col, scope, node=None, alias=None):
        self.module, self.how, self.name, self.line, self.col, self.scope = module, how, name, line, col, scope
        self.node = node  # the receiver of an attribute, the call of a keyword, the statement of an import
        self.alias = alias

    def target(self):
        return self.scope.find(self.name)


class Module(ast.NodeVisitor):
    def __init__(self, path, source):
        self.path, self.source, self.scopes, self.uses, self.stars = path, source, [], [], []
        self.tree = ast.parse(source)
        self.lines = source.split("\n")
        self.tokens = []
        for t in tokenize.generate_tokens(io.StringIO(source).readline):
            if t.type == tokenize.NAME:
                text = self.lines[t.start[0] - 1][: t.start[1]]
                self.tokens.append((t.start[0], len(text.encode("utf-8")), t.string))
        self.scope = Scope(self, "module", None, self.tree)
        self.visit(self.tree)

    def token(self, name, line, col, last=False, until=None):
        """Finds a name token at or after a place."""
        found = None
        for at in self.tokens:
            if until and (at[0], at[1]) >= until:
                break
            if at[2] == name and (at[0], at[1]) >= (line, col):
                found = at
                if not last:
                    break
        return found or (line, col, name)

    def add(self, how, name, line, col, node=None, alias=None, scope=None):
        self.uses.append(Use(self, how, name, line, col, scope or self.scope, node, alias))

    def bind(self, name, line, col, what, scope=None, **more):
        scope = scope or self.scope
        scope.names.setdefault(name, []).append(what)
        self.add("name", name, line, col, scope=scope, **more)

    def all(self, nodes):
        for n in nodes:
            if n is not None:
                self.visit(n)

    def inside(self, kind, node, visit):
        before, self.scope = self.scope, Scope(self, kind, self.scope, node)
        visit()
        self.scope = before

    def visit_Name(self, node):
        if isinstance(node.ctx, ast.Load):
            self.add("name", node.id, node.lineno, node.col_offset)
        else:
            self.bind(node.id, node.lineno, node.col_offset, getattr(self, "value", None) or node)

    def visit_Assign(self, node):
        self.visit(node.value)
        for t in node.targets:
            self.value = node.value if isinstance(t, ast.Name) else None
            self.visit(t)
            self.value = None
            if isinstance(t, ast.Name) and t.id == "__all__" and isinstance(node.value, (ast.List, ast.Tuple)):
                for s in node.value.elts:
                    if isinstance(s, ast.Constant) and isinstance(s.value, str):
                        self.text_use(s, s.value, self.scopes[0])

    @staticmethod
    def str_body_offset(line, node):
        """Byte offset of the first character inside a single-line string literal, or -1."""
        if node.lineno != node.end_lineno:
            return -1
        raw = line[node.col_offset : node.end_col_offset]
        i = 0
        while i < len(raw) and raw[i : i + 1] in (b"r", b"R", b"u", b"U", b"b", b"B", b"f", b"F"):
            i += 1
        if i >= len(raw) or raw[i : i + 1] not in (b'"', b"'"):
            return -1
        q = raw[i : i + 1]
        i += 3 if raw[i : i + 3] == q * 3 else 1
        return node.col_offset + i

    def text_use(self, node, name, scope):
        """Notes a name that stands in quotes."""
        line = self.lines[node.lineno - 1].encode("utf-8")
        body = self.str_body_offset(line, node)
        if body < 0:
            return
        at = line.find(name.encode("utf-8"), body, node.end_col_offset)
        if name.isidentifier() and at >= 0:
            self.add("name", name, node.lineno, at, scope=scope)

    def visit_AnnAssign(self, node):
        self.annotation(node.annotation)
        if node.value:
            self.visit(node.value)
        self.value = node
        self.visit(node.target) if isinstance(node.target, ast.Name) else None
        self.value = None
        if not isinstance(node.target, ast.Name):
            self.visit(node.target)

    def annotation(self, node):
        if node is None:
            return
        if isinstance(node, ast.Constant) and isinstance(node.value, str):
            line = self.lines[node.lineno - 1].encode("utf-8")
            body = self.str_body_offset(line, node)
            if body < 0 or "\n" in node.value:
                return
            at = line.find(node.value.encode("utf-8"), body, node.end_col_offset)
            if at < 0:
                return
            try:
                inner = ast.parse(node.value, mode="eval").body
            except SyntaxError:
                return
            inner_tokens = []
            try:
                for t in tokenize.generate_tokens(io.StringIO(node.value).readline):
                    if t.type == tokenize.NAME:
                        prefix = node.value[: t.start[1]]
                        inner_tokens.append((node.lineno, at + len(prefix.encode("utf-8")), t.string))
            except tokenize.TokenError:
                return
            for n in ast.walk(inner):
                if hasattr(n, "lineno"):
                    n.lineno, n.col_offset = node.lineno, n.col_offset + at
                    n.end_lineno, n.end_col_offset = node.lineno, n.end_col_offset + at
            saved_tokens = self.tokens
            self.tokens = inner_tokens
            try:
                self.visit(inner)
            finally:
                self.tokens = saved_tokens
            return
        if isinstance(node, ast.Subscript):
            self.visit(node.value)
            literal = getattr(node.value, "id", getattr(node.value, "attr", "")) == "Literal"
            for n in node.slice.elts if isinstance(node.slice, ast.Tuple) else [node.slice]:
                self.visit(n) if literal else self.annotation(n)
            return
        if isinstance(node, (ast.List, ast.BinOp)):
            for n in ast.iter_child_nodes(node):
                self.annotation(n)
            return
        self.visit(node)

    def visit_NamedExpr(self, node):
        self.visit(node.value)
        scope = self.scope
        while scope.kind == "comprehension":
            scope = scope.parent
        self.bind(node.target.id, node.target.lineno, node.target.col_offset, node.value, scope=scope)

    def function(self, node):
        args = node.args
        every = args.posonlyargs + args.args + ([args.vararg] if args.vararg else []) + args.kwonlyargs + ([args.kwarg] if args.kwarg else [])
        for a in every:
            self.annotation(a.annotation)
        self.all(args.defaults + args.kw_defaults)
        self.annotation(getattr(node, "returns", None))

        def body():
            for a in every:
                self.bind(a.arg, a.lineno, a.col_offset, a)
            self.all(node.body if isinstance(node.body, list) else [node.body])

        self.inside("function", node, body)

    def visit_FunctionDef(self, node):
        self.all(node.decorator_list)
        line, col, _ = self.token(node.name, node.lineno, node.col_offset)
        self.bind(node.name, line, col, node)
        self.with_types(node, lambda: self.function(node))

    visit_AsyncFunctionDef = visit_FunctionDef
    visit_Lambda = function

    def with_types(self, node, visit):
        params = getattr(node, "type_params", [])
        if not params:
            return visit()

        def both():
            for p in params:
                line, col, _ = self.token(p.name, p.lineno, p.col_offset)
                self.bind(p.name, line, col, p)
                for field in ("bound", "default_value"):
                    if getattr(p, field, None):
                        self.visit(getattr(p, field))
            visit()

        self.inside("function", node, both)

    def visit_TypeAlias(self, node):
        self.visit(node.name)
        self.with_types(node, lambda: self.visit(node.value))

    def visit_ClassDef(self, node):
        self.all(node.decorator_list)
        line, col, _ = self.token(node.name, node.lineno, node.col_offset)
        self.bind(node.name, line, col, node)

        def rest():
            self.all(node.bases + node.keywords)
            self.inside("class", node, lambda: self.all(node.body))

        self.with_types(node, rest)

    def comprehension(self, node):
        first = node.generators[0]
        self.visit(first.iter)

        def rest():
            for g in node.generators:
                self.visit(g.target)
                if g is not first:
                    self.visit(g.iter)
                self.all(g.ifs)
            self.all([node.key, node.value] if isinstance(node, ast.DictComp) else [node.elt])

        self.inside("comprehension", node, rest)

    visit_ListComp = visit_SetComp = visit_DictComp = visit_GeneratorExp = comprehension

    def imports(self, node):
        for a in node.names:
            if a.name == "*":
                self.stars.append(node)
                continue
            name = a.asname or a.name.split(".")[0]
            line, col = a.lineno, a.col_offset
            if a.asname:
                line, col, _ = self.token(name, line, col, last=True, until=(a.end_lineno, a.end_col_offset))
                if isinstance(node, ast.ImportFrom):
                    self.add("imported", a.name, a.lineno, a.col_offset, node=node, alias=a)
            self.bind(name, line, col, (node, a), node=node, alias=a)

    visit_Import = visit_ImportFrom = imports

    def declared(self, node):
        line, col = node.lineno, node.col_offset
        for name in node.names:
            self.scope.outer[name] = "global" if isinstance(node, ast.Global) else "nonlocal"
            line, col, _ = self.token(name, line, col)
            if isinstance(node, ast.Global):
                self.module_scope().names.setdefault(name, [])
            self.add("name", name, line, col)
            col += 1

    visit_Global = visit_Nonlocal = declared

    def module_scope(self):
        return self.scopes[0]

    def visit_ExceptHandler(self, node):
        if node.type:
            self.visit(node.type)
        if node.name:
            line, col, _ = self.token(node.name, node.type.end_lineno, node.type.end_col_offset)
            self.bind(node.name, line, col, node)
        self.all(node.body)

    def visit_MatchAs(self, node):
        if node.pattern:
            self.visit(node.pattern)
        if node.name:
            end = node.pattern
            line, col, _ = self.token(node.name, end.end_lineno if end else node.lineno, end.end_col_offset if end else node.col_offset)
            self.bind(node.name, line, col, node)

    visit_MatchStar = visit_MatchAs

    def visit_MatchStar(self, node):
        if node.name:
            line, col, _ = self.token(node.name, node.lineno, node.col_offset)
            self.bind(node.name, line, col, node)

    def visit_MatchMapping(self, node):
        self.generic_visit(node)
        if node.rest:
            line, col, _ = self.token(node.rest, node.lineno, node.col_offset, last=True, until=(node.end_lineno, node.end_col_offset))
            self.bind(node.rest, line, col, node)

    def visit_Attribute(self, node):
        self.visit(node.value)
        line, col, _ = self.token(
            node.attr, node.value.end_lineno, node.value.end_col_offset, until=(node.end_lineno, node.end_col_offset)
        )
        self.add("attribute", node.attr, line, col, node=node.value)

    def visit_Call(self, node):
        self.visit(node.func)
        self.all(node.args)
        for k in node.keywords:
            if k.arg:
                self.add("keyword", k.arg, k.lineno, k.col_offset, node=node)
            self.visit(k.value)

    def class_of_method(self, scope):
        """Returns the class whose method a scope is in, and the method's first argument."""
        while scope:
            if scope.kind == "function" and scope.parent and isinstance(scope.node, FUNCTIONS):
                up = scope.parent
                if up.kind == "function" and up.node is scope.node:
                    up = up.parent  # it has type parameters
                if up.kind == "class":
                    args = scope.node.args.posonlyargs + scope.node.args.args
                    return up, args[0].arg if args else None
            scope = scope.parent
        return None, None


modules = {}
broken = []
for path, source in SOURCES.items():
    try:
        modules[path] = Module(path, source)
    except (SyntaxError, tokenize.TokenError, ValueError) as e:
        if path == FILE:
            print(json.dumps({"error": "fix the syntax error first: line %s: %s" % (getattr(e, "lineno", "?"), getattr(e, "msg", e))}))
            sys.exit()
        broken.append(path)


def module_file(path, dotted, level):
    """Returns the file of the project that a module is, when it is imported from path."""
    parts = dotted.split(".") if dotted else []
    if level:
        base = os.path.dirname(path)
        for _ in range(level - 1):
            base = os.path.dirname(base)
        bases = [base]
    else:
        bases = [os.path.dirname(path), ROOT, os.path.join(ROOT, "src")]
    for base in bases:
        p = os.path.join(base, *parts)
        for f in (p + ".py", os.path.join(p, "__init__.py")):
            if f in modules and f != path:
                return f
    return None


def denotes(use_scope, expr):
    """Returns (path, dotted, level) if an expression is a module."""
    if isinstance(expr, ast.Name):
        scope = use_scope.find(expr.id)
        for what in scope.names.get(expr.id, ()) if scope else ():
            if isinstance(what, tuple):
                node, alias = what
                if isinstance(node, ast.Import):
                    return (scope.module.path, alias.name if alias.asname else alias.name.split(".")[0], 0)
                return (scope.module.path, (node.module + "." if node.module else "") + alias.name, node.level)
    elif isinstance(expr, ast.Attribute):
        m = denotes(use_scope, expr.value)
        if m:
            return (m[0], m[1] + "." + expr.attr, m[2])
    return None


def origin(module, scope, name, seen=()):
    """Follows imports to where a module-level name comes from: (module, scope)."""
    for what in scope.names.get(name, ()):
        if isinstance(what, tuple) and isinstance(what[0], ast.ImportFrom) and what[1].asname is None:
            f = module_file(module.path, what[0].module or "", what[0].level)
            if f and f not in seen and name in modules[f].scopes[0].names:
                return origin(modules[f], modules[f].scopes[0], name, (*seen, f))
    return module, scope


def classes_named(scope, expr):
    """Returns the class scope that an expression is, if it is a class of the project."""
    found = None
    if isinstance(expr, ast.Name):
        s = scope.find(expr.id)
        if s:
            found = (s, expr.id)
            for what in s.names.get(expr.id, ()):
                if isinstance(what, tuple) and isinstance(what[0], ast.ImportFrom):
                    f = module_file(s.module.path, what[0].module or "", what[0].level)
                    if f:
                        found = (origin(modules[f], modules[f].scopes[0], what[1].name)[1], what[1].name)
    elif isinstance(expr, ast.Attribute):
        m = denotes(scope, expr.value)
        f = m and module_file(*m)
        if f:
            found = (origin(modules[f], modules[f].scopes[0], expr.attr)[1], expr.attr)
    if found:
        for n in found[0].names.get(found[1], ()):
            if isinstance(n, ast.ClassDef):
                return CLASS[n]
    return None


CLASSES = [s for m in modules.values() for s in m.scopes if s.kind == "class"]
CLASS = {c.node: c for c in CLASSES}
BASES = {c: [b for b in (classes_named(c.parent, e) for e in c.node.bases) if b] for c in CLASSES}


def family(c):
    """Returns a class and all that inherit from it or that it inherits from, in any number of steps."""
    out, todo = set(), [c]
    while todo:
        c = todo.pop()
        if c not in out:
            out.add(c)
            todo += BASES[c] + [d for d in CLASSES if c in BASES[d]]
    return out


def class_of(use):
    """Returns the class of the object whose attribute is used, False if it is something else, or None."""
    expr = use.node
    cls, first = use.module.class_of_method(use.scope)
    if isinstance(expr, ast.Call) and isinstance(expr.func, ast.Name) and expr.func.id == "super":
        return cls
    if isinstance(expr, ast.Call):
        return classes_named(use.scope, expr.func)
    if isinstance(expr, (ast.Constant, ast.JoinedStr, ast.List, ast.Dict, ast.Set, ast.Tuple) + COMPREHENSIONS):
        return False
    if cls and isinstance(expr, ast.Name) and expr.id == first:
        return cls
    found = classes_named(use.scope, expr)
    if found:
        return found
    if denotes(use.scope, expr):
        return False
    if isinstance(expr, ast.Name):
        scope = use.scope.find(expr.id)
        kinds = set()
        for what in scope.names.get(expr.id, ()) if scope else ():
            if isinstance(what, ast.Call):
                kinds.add(classes_named(scope, what.func))
            elif isinstance(what, (ast.arg, ast.AnnAssign)) and what.annotation is not None:
                note = what.annotation
                if isinstance(note, ast.Constant) and isinstance(note.value, str) and note.value.isidentifier():
                    note = ast.Name(note.value)
                kinds.add(classes_named(scope.parent or scope, note))
            else:
                kinds.add(None)
        if len(kinds) == 1:
            return kinds.pop()
    return None


USES = [u for m in modules.values() for u in m.uses]


STORED = {
    (m.path, n.value.end_lineno, n.value.end_col_offset)
    for m in modules.values()
    for n in ast.walk(m.tree)
    if isinstance(n, ast.Attribute) and not isinstance(n.ctx, ast.Load)
}


def stored(use):
    return (use.module.path, use.node.end_lineno, use.node.end_col_offset) in STORED


ASSIGNED = {(class_of(u), u.name) for u in USES if u.how == "attribute" and stored(u)}


def defines(c, name):
    """Reports whether a class has a member, by a definition or by an assignment to self."""
    return name in c.names or (c, name) in ASSIGNED


BUILTIN_MEMBERS = {a for t in (str, bytes, bytearray, int, float, list, dict, set, frozenset, tuple, io.TextIOWrapper, io.BytesIO, type, object, Exception) for a in dir(t)}

edits = {}  # (path, line, col): text
left = []
bindings = set()  # (scope, name) that are renamed


def edit(use, text=None):
    edits[(use.module.path, use.line, use.col)] = text or NEW


def place(use):
    return "%s:%d" % (os.path.relpath(use.module.path, ROOT), use.line)


def rename_binding(scope, name):
    """Renames a variable, function or class, and what imports it."""
    todo = [(scope, name)]
    while todo:
        s, n = todo.pop()
        if (s, n) in bindings:
            continue
        bindings.add((s, n))
        for u in s.module.uses:
            if u.how == "name" and u.name == n and u.target() is s:
                alias = u.alias
                if alias is None or alias.asname:
                    edit(u)
                elif isinstance(u.node, ast.ImportFrom) and from_renamed(u):
                    edit(u)
                elif "." in alias.name:
                    raise Refused("%s is part of the package name %s" % (n, alias.name))
                else:
                    edit(u, "%s as %s" % (n, NEW))
        if s.kind != "module":
            continue
        for m in modules.values():
            for u in m.uses:
                if u.how in ("name", "imported") and u.alias is not None and u.name == n and isinstance(u.node, ast.ImportFrom) and module_file(m.path, u.node.module or "", u.node.level) == s.module.path and u.alias.name == n:
                    edit(u)
                    if u.how == "name":
                        todo.append((u.scope.find(n) or u.scope, n))
                elif u.how == "attribute" and u.name == n:
                    d = denotes(u.scope, u.node)
                    if d and module_file(*d) == s.module.path:
                        edit(u)
            for star in m.stars:
                if module_file(m.path, star.module or "", star.level) == s.module.path:
                    for u in m.uses:
                        if u.how == "name" and u.name == n and u.target() is None:
                            edit(u)
                            if NEW in m.scopes[0].names:
                                raise Refused("%s already has a name %s" % (os.path.relpath(m.path, ROOT), NEW))


def from_renamed(u):
    f = module_file(u.module.path, u.node.module or "", u.node.level)
    return f is not None and (modules[f].scopes[0], u.alias.name) in bindings


def member_uses(name, fam):
    """Yields the uses of a class member, and tells which are doubtful."""
    others = [c for c in CLASSES if c not in fam and defines(c, name)]
    sure = not others and name not in BUILTIN_MEMBERS
    for u in USES:
        if u.how == "attribute" and u.name == name:
            c = class_of(u)
            if c in fam or (c is None and sure):
                yield u, True
            elif c is None:
                yield u, False


def rename_member(c, name):
    if name.startswith("__") and name.endswith("__"):
        raise Refused("%s has a special meaning in Python" % name)
    fam = family(c)
    for d in fam:
        if defines(d, NEW):
            raise Refused("class %s already has a member %s" % (d.node.name, NEW))
    for d in fam:
        for u in d.module.uses:
            if u.how == "name" and u.name == name and u.target() is d:
                edit(u)
                bindings.add((d, name))
    for u, sure in member_uses(name, fam):
        if sure:
            edit(u)
        else:
            left.append(place(u))
    for u in USES:  # arguments of data classes
        if u.how == "keyword" and u.name == name and classes_named(u.scope, u.node.func) in fam:
            if any(isinstance(w, ast.AnnAssign) for d in fam for w in d.names.get(name, ())):
                edit(u)


def rename_parameter(scope, name):
    rename_binding(scope, name)
    fn = scope.node
    if not isinstance(fn, FUNCTIONS):
        return
    owner = scope.parent
    if owner.kind == "function" and owner.node is fn:
        owner = owner.parent
    for u in USES:
        if u.how != "keyword" or u.name != name:
            continue
        func = u.node.func
        if owner.kind == "class":
            if fn.name == "__init__":
                if classes_named(u.scope, func) is owner:
                    edit(u)
                continue
            if isinstance(func, ast.Attribute) and func.attr == fn.name:
                receiver = Use(u.module, "attribute", fn.name, 0, 0, u.scope, func.value)
                c = class_of(receiver)
                if c in family(owner) or (c is None and not any(d not in family(owner) and defines(d, fn.name) for d in CLASSES) and fn.name not in BUILTIN_MEMBERS):
                    edit(u)
                elif c is None:
                    left.append(place(u))
        elif isinstance(func, ast.Name) and func.id == fn.name:
            s = u.scope.find(fn.name)
            if s and origin(s.module, s, fn.name)[1] is owner:
                edit(u)
        elif isinstance(func, ast.Attribute) and func.attr == fn.name:
            d = denotes(u.scope, func.value)
            f = d and module_file(*d)
            if f and origin(modules[f], modules[f].scopes[0], fn.name)[1] is owner:
                edit(u)


def start(use):
    if use.how == "keyword":
        func = use.node.func
        c = classes_named(use.scope, func)
        for m in modules.values():
            for s in m.scopes:
                if not isinstance(s.node, FUNCTIONS) or s.kind != "function" or use.name not in s.names:
                    continue
                if c and s.parent is c and s.node.name == "__init__" or isinstance(func, ast.Name) and s.node.name == func.id and use.scope.find(func.id) and origin(use.module, use.scope.find(func.id), func.id)[1] is s.parent:
                    return rename_parameter(s, use.name)
        if c and use.name in c.names:
            return rename_member(c, use.name)
        raise Refused("cannot tell which function takes %s" % use.name)
    if use.how == "imported":
        f = module_file(use.module.path, use.node.module or "", use.node.level)
        if f and use.name in modules[f].scopes[0].names:
            return rename_binding(origin(modules[f], modules[f].scopes[0], use.name)[1], use.name)
        raise Refused("%s is not defined in this project" % use.name)
    if use.how == "attribute":
        d = denotes(use.scope, use.node)
        if d:
            f = module_file(*d)
            if f and use.name in modules[f].scopes[0].names:
                return rename_binding(origin(modules[f], modules[f].scopes[0], use.name)[1], use.name)
            raise Refused("%s is not defined in this project" % use.name)
        c = class_of(use)
        if c:
            return rename_member(c, use.name)
        families = []
        for k in CLASSES if c is None else []:
            if defines(k, use.name) and not any(k in f for f in families):
                families.append(family(k))
        if len(families) == 1:
            return rename_member(next(iter(families[0])), use.name)
        if not families:
            raise Refused("%s is not defined in this project" % use.name)
        raise Refused("several classes have a member %s, rename it where its class defines it" % use.name)

    scope = use.target()
    if scope is None:
        if hasattr(builtins, use.name):
            raise Refused("%s is built into Python" % use.name)
        for star in use.module.stars:
            f = module_file(use.module.path, star.module or "", star.level)
            if f and use.name in modules[f].scopes[0].names:
                return rename_binding(origin(modules[f], modules[f].scopes[0], use.name)[1], use.name)
        raise Refused("%s is not defined in this project" % use.name)
    if scope.kind == "class":
        return rename_member(scope, use.name)
    if scope.kind == "function" and any(isinstance(w, ast.arg) for w in scope.names.get(use.name, ())):
        return rename_parameter(scope, use.name)
    return rename_binding(origin(scope.module, scope, use.name)[1], use.name)


def meaning(module):
    """What each name in a module refers to."""
    return [u.target().number if u.target() else None for u in module.uses if u.how == "name"]


def main():
    if not NEW.isidentifier() or keyword.iskeyword(NEW):
        raise Refused("%r is not a valid Python name" % NEW)
    module = modules[FILE]
    here = [u for u in module.uses if u.name == OLD and u.line == req["line"] and u.col <= req["col"] <= u.col + len(OLD.encode("utf-8"))]
    if here:
        start(here[0])
    elif OLD in module.scopes[0].names:
        rename_binding(origin(module, module.scopes[0], OLD)[1], OLD)
    else:
        raise Refused("put the cursor on %s" % OLD)

    for scope, name in bindings:
        if NEW in scope.names:
            raise Refused("there is already a %s in %s" % (NEW, os.path.relpath(scope.module.path, ROOT)))
    out = {}
    for path in {p for p, _, _ in edits}:
        lines = [ln.encode("utf-8") for ln in modules[path].lines]
        for (p, line, col), text in sorted(edits.items(), reverse=True):
            if p != path:
                continue
            ln, old = lines[line - 1], OLD.encode("utf-8")
            if ln[col : col + len(old)] != old:
                raise Refused("cannot locate %s in line %d of %s" % (OLD, line, os.path.relpath(path, ROOT)))
            lines[line - 1] = ln[:col] + text.encode("utf-8") + ln[col + len(old) :]
        out[path] = b"\n".join(lines).decode("utf-8")
        if meaning(Module(path, out[path])) != meaning(modules[path]):
            raise Refused("%s would mean something else in %s" % (NEW, os.path.relpath(path, ROOT)))
    for path in broken:
        left.append(os.path.relpath(path, ROOT) + " (has a syntax error)")
    return {"files": out, "count": len(edits), "left": left}


try:
    result = main()
except Refused as e:
    result = {"error": str(e)}
except RecursionError:
    result = {"error": "the code is nested too deeply"}
json.dump(result, sys.stdout)
