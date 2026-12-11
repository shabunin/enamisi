# Reads a Python file on stdin and writes what is in it as JSON: its symbols, the problems
# found in it and the spans of its blocks. It is run with -I, so it imports nothing of the project.
import ast, builtins, json, re, sys

src = sys.stdin.read()
lines = src.split("\n")
file_name = sys.argv[1] if len(sys.argv) > 1 else ""
out = {"symbols": [], "diags": [], "spans": [], "imports": []}

try:
    tree = ast.parse(src)
except SyntaxError as e:
    out["diags"].append({
        "code": "PY-SYNTAX",
        "severity": "error",
        "message": f"{e.msg}",
        "line": max(1, e.lineno or 1),
        "col": max(1, e.offset or 1),
    })
    print(json.dumps(out))
    sys.exit(0)

def fmt_args(args):
    parts = []
    pos_only = getattr(args, "posonlyargs", [])
    all_pos = list(pos_only) + list(args.args)
    defaults = [None] * (len(all_pos) - len(args.defaults)) + list(args.defaults)
    for idx, (a, d) in enumerate(zip(all_pos, defaults)):
        s = a.arg
        if a.annotation is not None:
            try: s += ": " + ast.unparse(a.annotation)
            except Exception: pass
        if d is not None:
            try: s += "=" + ast.unparse(d)
            except Exception: pass
        parts.append(s)
        if pos_only and idx == len(pos_only) - 1:
            parts.append("/")
    if args.vararg:
        s = "*" + args.vararg.arg
        if args.vararg.annotation is not None:
            try: s += ": " + ast.unparse(args.vararg.annotation)
            except Exception: pass
        parts.append(s)
    elif args.kwonlyargs:
        parts.append("*")
    for a, d in zip(args.kwonlyargs, args.kw_defaults):
        s = a.arg
        if a.annotation is not None:
            try: s += ": " + ast.unparse(a.annotation)
            except Exception: pass
        if d is not None:
            try: s += "=" + ast.unparse(d)
            except Exception: pass
        parts.append(s)
    if args.kwarg:
        s = "**" + args.kwarg.arg
        if args.kwarg.annotation is not None:
            try: s += ": " + ast.unparse(args.kwarg.annotation)
            except Exception: pass
        parts.append(s)
    return ", ".join(parts)

imported_names = {}
used_names = set()
assigned_names = set(dir(builtins))

has_star_import = False

def collect_target_names(target, out_list):
    if isinstance(target, ast.Name):
        out_list.append(target)
    elif isinstance(target, (ast.Tuple, ast.List)):
        for elt in target.elts:
            collect_target_names(elt, out_list)
    elif isinstance(target, ast.Starred):
        collect_target_names(target.value, out_list)

def collect_scope_decls(stmts):
    bound = {}
    locals_assign = []
    global_names = set()
    nonlocal_names = set()
    def scan(node):
        if isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef, ast.ClassDef)):
            bound.setdefault(node.name, (node.lineno, node.col_offset + 1))
            return
        if isinstance(node, (ast.ListComp, ast.SetComp, ast.DictComp, ast.GeneratorExp)):
            # A := in a comprehension binds in the scope around it.
            for sub in ast.walk(node):
                if isinstance(sub, ast.NamedExpr) and isinstance(sub.target, ast.Name):
                    bound.setdefault(sub.target.id, (sub.target.lineno, sub.target.col_offset + 1))
            return
        if isinstance(node, ast.Lambda):
            return
        if hasattr(ast, "TypeAlias") and isinstance(node, ast.TypeAlias):
            if isinstance(node.name, ast.Name):
                bound.setdefault(node.name.id, (node.lineno, node.col_offset + 1))
            return
        if hasattr(ast, "MatchAs") and isinstance(node, (ast.MatchAs, ast.MatchStar)) and node.name:
            bound.setdefault(node.name, (node.lineno, node.col_offset + 1))
        if hasattr(ast, "MatchMapping") and isinstance(node, ast.MatchMapping) and node.rest:
            bound.setdefault(node.rest, (node.lineno, node.col_offset + 1))
        if isinstance(node, ast.Global):
            global_names.update(node.names)
        elif isinstance(node, ast.Nonlocal):
            nonlocal_names.update(node.names)
        elif isinstance(node, ast.Import):
            for al in node.names:
                nm = al.asname or al.name.split(".")[0]
                bound.setdefault(nm, (node.lineno, node.col_offset + 1))
        elif isinstance(node, ast.ImportFrom):
            for al in node.names:
                if al.name != "*":
                    nm = al.asname or al.name
                    bound.setdefault(nm, (node.lineno, node.col_offset + 1))
        elif isinstance(node, ast.Assign):
            for t in node.targets:
                ns = []
                collect_target_names(t, ns)
                for n in ns:
                    bound.setdefault(n.id, (n.lineno, n.col_offset + 1))
                # Like pyflakes and PyCharm: what is unpacked may go unused, unless it is
                # a, b = 1, 2 which assigns each.
                if isinstance(t, ast.Name):
                    locals_assign.append((t.id, t.lineno, t.col_offset + 1))
                elif isinstance(t, ast.Tuple) and isinstance(node.value, ast.Tuple) and len(t.elts) == len(node.value.elts) and \
                        not any(isinstance(e, ast.Starred) for e in t.elts + node.value.elts):
                    for e in t.elts:
                        if isinstance(e, ast.Name):
                            locals_assign.append((e.id, e.lineno, e.col_offset + 1))
        elif isinstance(node, ast.AnnAssign):
            if isinstance(node.target, ast.Name):
                bound.setdefault(node.target.id, (node.target.lineno, node.target.col_offset + 1))
                if node.value is not None:
                    locals_assign.append((node.target.id, node.target.lineno, node.target.col_offset + 1))
        elif isinstance(node, ast.AugAssign):
            if isinstance(node.target, ast.Name):
                bound.setdefault(node.target.id, (node.target.lineno, node.target.col_offset + 1))
        elif isinstance(node, ast.NamedExpr):
            bound.setdefault(node.target.id, (node.target.lineno, node.target.col_offset + 1))
        elif isinstance(node, (ast.For, ast.AsyncFor)):
            ns = []
            collect_target_names(node.target, ns)
            for n in ns:
                bound.setdefault(n.id, (n.lineno, n.col_offset + 1))
        elif isinstance(node, (ast.With, ast.AsyncWith)):
            for item in node.items:
                if item.optional_vars is not None:
                    ns = []
                    collect_target_names(item.optional_vars, ns)
                    for n in ns:
                        bound.setdefault(n.id, (n.lineno, n.col_offset + 1))
        elif isinstance(node, ast.ExceptHandler):
            if node.name:
                bound.setdefault(node.name, (node.lineno, node.col_offset + 1))
        for ch in ast.iter_child_nodes(node):
            scan(ch)
    for st in stmts:
        scan(st)
    return bound, locals_assign, global_names, nonlocal_names

builtin_allow = set(dir(builtins)) | {
    "__name__", "__file__", "__doc__", "__package__", "__spec__", "__loader__",
    "__builtins__", "__cached__", "__annotations__", "__all__",
    "WindowsError",  # a builtin on Windows
}
if file_name == "__init__.py":
    builtin_allow.add("__path__")

def char_col(ln, col):
    """Returns the column in characters of what is col bytes into line ln."""
    if 1 <= ln <= len(lines):
        return len(lines[ln - 1].encode()[:col].decode(errors="ignore"))
    return col

def walk_node(node, class_name=""):
    global has_star_import
    for child in ast.iter_child_nodes(node):
        if isinstance(child, ast.Import):
            for alias in child.names:
                bound = alias.asname or alias.name.split(".")[0]
                imported_names[bound] = (child, alias, alias.name)
                assigned_names.add(bound)
                out["imports"].append(alias.name)
        elif isinstance(child, ast.ImportFrom):
            mod = child.module or ""
            for alias in child.names:
                if alias.name == "*":
                    has_star_import = True
                    continue
                bound = alias.asname or alias.name
                imported_names[bound] = (child, alias, f"{mod}.{alias.name}" if mod else alias.name)
                assigned_names.add(bound)
                out["imports"].append(mod or alias.name)
        elif isinstance(child, ast.ClassDef):
            bases = []
            for b in child.bases:
                try: bases.append(ast.unparse(b))
                except Exception: pass
            sig = f"class {child.name}({', '.join(bases)}):" if bases else f"class {child.name}:"
            doc = (ast.get_docstring(child) or "").splitlines()[0] if ast.get_docstring(child) else ""
            out["symbols"].append({
                "name": child.name, "kind": "class", "receiver": class_name,
                "signature": sig, "doc": doc,
                "line": child.lineno, "col": child.col_offset + 1,
                "end_line": getattr(child, "end_lineno", child.lineno) or child.lineno,
            })
            out["spans"].append({
                "kind": "class", "name": child.name,
                "start_line": child.lineno,
                "end_line": getattr(child, "end_lineno", child.lineno) or child.lineno,
            })
            assigned_names.add(child.name)
            walk_node(child, child.name)
            continue
        elif isinstance(child, (ast.FunctionDef, ast.AsyncFunctionDef)):
            prefix = "async def" if isinstance(child, ast.AsyncFunctionDef) else "def"
            ret = ""
            if child.returns is not None:
                try: ret = " -> " + ast.unparse(child.returns)
                except Exception: pass
            sig = f"{prefix} {child.name}({fmt_args(child.args)}){ret}"
            doc = (ast.get_docstring(child) or "").splitlines()[0] if ast.get_docstring(child) else ""
            kind = "method" if class_name else "func"
            out["symbols"].append({
                "name": child.name, "kind": kind, "receiver": class_name,
                "signature": sig, "doc": doc,
                "line": child.lineno, "col": child.col_offset + 1,
                "end_line": getattr(child, "end_lineno", child.lineno) or child.lineno,
            })
            out["spans"].append({
                "kind": "func", "name": child.name,
                "start_line": child.lineno,
                "end_line": getattr(child, "end_lineno", child.lineno) or child.lineno,
            })
            assigned_names.add(child.name)
            for d in list(child.args.defaults) + [x for x in child.args.kw_defaults if x is not None]:
                if isinstance(d, (ast.List, ast.Dict, ast.Set)):
                    out["diags"].append({
                        "code": "PY-WARN01", "severity": "warning",
                        "message": f"mutable default argument in '{child.name}()'; default to None instead",
                        "line": child.lineno, "col": child.col_offset + 1,
                    })
            walk_node(child, class_name)
            continue
        elif isinstance(child, ast.Assign) and isinstance(node, ast.Module):
            for t in child.targets:
                if isinstance(t, ast.Name):
                    assigned_names.add(t.id)
                    if t.id.isupper() and len(t.id) >= 2:
                        val = ""
                        try: val = ast.unparse(child.value)
                        except Exception: pass
                        out["symbols"].append({
                            "name": t.id, "kind": "const", "receiver": "",
                            "signature": f"{t.id} = {val[:48]}", "doc": "",
                            "line": child.lineno, "col": child.col_offset + 1,
                            "end_line": getattr(child, "end_lineno", child.lineno) or child.lineno,
                        })
        elif isinstance(child, ast.If):
            out["spans"].append({
                "kind": "if", "name": "if",
                "start_line": child.lineno,
                "end_line": getattr(child, "end_lineno", child.lineno) or child.lineno,
                "has_else": len(child.orelse) > 0,
            })
        elif isinstance(child, (ast.For, ast.AsyncFor)):
            out["spans"].append({
                "kind": "for", "name": "for",
                "start_line": child.lineno,
                "end_line": getattr(child, "end_lineno", child.lineno) or child.lineno,
            })
        elif isinstance(child, ast.While):
            out["spans"].append({
                "kind": "while", "name": "while",
                "start_line": child.lineno,
                "end_line": getattr(child, "end_lineno", child.lineno) or child.lineno,
            })
        elif isinstance(child, ast.Try):
            out["spans"].append({
                "kind": "try", "name": "try",
                "start_line": child.lineno,
                "end_line": getattr(child, "end_lineno", child.lineno) or child.lineno,
            })
            for h in child.handlers:
                if h.type is None:
                    diag = {
                        "code": "PY-WARN02", "severity": "warning",
                        "message": "bare except: catches KeyboardInterrupt/SystemExit; use except Exception:",
                        "line": h.lineno, "col": h.col_offset + 1,
                    }
                    raw_ln = lines[h.lineno - 1] if 0 <= h.lineno - 1 < len(lines) else ""
                    at = char_col(h.lineno, h.col_offset)
                    m = re.match(r"except\s*:", raw_ln[at:])
                    if m:
                        diag.update({
                            "fix_title": "Replace bare 'except:' with 'except Exception:'",
                            "fix_line": h.lineno, "fix_was": raw_ln,
                            "fix_repl": raw_ln[:at] + "except Exception:" + raw_ln[at + m.end():],
                        })
                    out["diags"].append(diag)
        elif isinstance(child, (ast.With, ast.AsyncWith)):
            out["spans"].append({
                "kind": "with", "name": "with",
                "start_line": child.lineno,
                "end_line": getattr(child, "end_lineno", child.lineno) or child.lineno,
            })
        walk_node(child, class_name)

walk_node(tree)

def annotation_names(node):
    """Yields the names read by a string annotation, such as "Foo" or "list[Foo]"."""
    for sub in ast.walk(node):
        if isinstance(sub, ast.Constant) and isinstance(sub.value, str):
            try:
                parsed = ast.parse(sub.value.strip(), mode="eval")
            except SyntaxError:
                continue
            for n in ast.walk(parsed):
                if isinstance(n, ast.Name):
                    yield n.id

def exported_names():
    """Returns the names that __all__ lists: a module gives them away, so their imports are used."""
    found = set()
    for node in ast.walk(tree):
        value = None
        if isinstance(node, (ast.Assign, ast.AugAssign, ast.AnnAssign)):
            targets = node.targets if isinstance(node, ast.Assign) else [node.target]
            if any(isinstance(t, ast.Name) and t.id == "__all__" for t in targets):
                value = node.value
        elif isinstance(node, ast.Call) and isinstance(node.func, ast.Attribute) and \
                isinstance(node.func.value, ast.Name) and node.func.value.id == "__all__":
            value = node
        if value is not None:
            for c in ast.walk(value):
                if isinstance(c, ast.Constant) and isinstance(c.value, str):
                    found.add(c.value)
    return found

for node in ast.walk(tree):
    if isinstance(node, ast.Name) and isinstance(node.ctx, (ast.Load, ast.Del)):
        used_names.add(node.id)
    elif isinstance(node, ast.arg) and node.annotation is not None:
        used_names.update(annotation_names(node.annotation))
    elif isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef)) and node.returns is not None:
        used_names.update(annotation_names(node.returns))
    elif isinstance(node, ast.AnnAssign):
        used_names.update(annotation_names(node.annotation))
        if node.value is not None and (getattr(node.annotation, "id", "") or getattr(node.annotation, "attr", "")) == "TypeAlias":
            used_names.update(annotation_names(node.value))  # X: TypeAlias = "Foo"
    elif isinstance(node, ast.Global):
        used_names.update(node.names)  # given to the module, for others to use
    elif isinstance(node, ast.Subscript):
        used_names.update(annotation_names(node.slice))  # Optional["Foo"]
    elif isinstance(node, ast.Call) and (getattr(node.func, "id", "") or getattr(node.func, "attr", "")) in ("cast", "TypeVar", "NewType"):
        for a in node.args + [k.value for k in node.keywords]:
            used_names.update(annotation_names(a))  # cast("Foo", x), TypeVar("T", bound="Foo")
    elif hasattr(ast, "TypeAlias") and isinstance(node, ast.TypeAlias):
        used_names.update(annotation_names(node.value))
used_names |= exported_names()

parents = {}
for node in ast.walk(tree):
    for field, value in ast.iter_fields(node):
        if isinstance(value, list):
            for i, ch in enumerate(value):
                if isinstance(ch, ast.stmt):
                    parents[id(ch)] = value

def own_lines(st):
    """Reports whether statement st is alone on its lines, but for a comment after it."""
    first, last = st.lineno, st.end_lineno
    if not lines[first - 1][:char_col(first, st.col_offset)].strip() == "":
        return False
    rest = lines[last - 1][char_col(last, st.end_col_offset):].strip()
    return rest == "" or rest.startswith("#")

def remove_lines(first, last, indent):
    """Returns the fix that removes lines first to last: one next to them stands for them, as a fix
    replaces lines. A block left empty gets pass."""
    if indent is not None:
        return {"fix_line": first, "fix_was": "\n".join(lines[first - 1:last]), "fix_repl": indent + "pass"}
    if first > 1:
        return {"fix_line": first - 1, "fix_was": "\n".join(lines[first - 2:last]), "fix_repl": lines[first - 2]}
    if last < len(lines):
        return {"fix_line": first, "fix_was": "\n".join(lines[first - 1:last + 1]), "fix_repl": lines[last]}
    return {"fix_line": first, "fix_was": "\n".join(lines[first - 1:last]), "fix_repl": ""}

class_bodies = {id(n.body) for n in ast.walk(tree) if isinstance(n, ast.ClassDef)}

def binds(stmts, name):
    """Reports whether statements bind name, but not in functions or classes they define."""
    for st in stmts:
        for n in ast.walk(st):
            if isinstance(n, ast.Name) and n.id == name and isinstance(n.ctx, ast.Store):
                return True
            if isinstance(n, (ast.FunctionDef, ast.AsyncFunctionDef, ast.ClassDef)) and n.name == name:
                return True
            if isinstance(n, (ast.Import, ast.ImportFrom)) and any((a.asname or a.name.split(".")[0]) == name for a in n.names):
                return True
    return False

branches_of = {}  # a statement in a try or an if: all the branches of it
for node in ast.walk(tree):
    if isinstance(node, (ast.Try, getattr(ast, "TryStar", ast.Try))):
        branches = [node.body, node.orelse] + [h.body for h in node.handlers]
    elif isinstance(node, ast.If):
        branches = [node.body, node.orelse]
    else:
        continue
    for b in branches:
        for x in b:
            branches_of[id(x)] = (b, branches)

def has_alternative(st, name):
    """Reports whether import st is one of the ways a try or an if has to bind the name, as in
    try: import fcntl / except ImportError: fcntl = None."""
    if id(st) not in branches_of:
        return False
    own, branches = branches_of[id(st)]
    return any(binds(other, name) for other in branches if other is not own)

def unused_import_fix(st, alias):
    """Returns how to remove alias from import statement st, or None if it cannot be done neatly."""
    if not own_lines(st):
        return None
    block = parents.get(id(st))
    rest = [a for a in st.names if a is not alias]
    if not rest:
        alone = block is not None and len(block) == 1
        indent = lines[st.lineno - 1][:char_col(st.lineno, st.col_offset)] if alone else None
        return remove_lines(st.lineno, st.end_lineno, indent)
    if st.lineno == st.end_lineno:
        line = lines[st.lineno - 1]
        kept = type(st)(**{**{f: getattr(st, f) for f in st._fields}, "names": rest})
        repl = line[:char_col(st.lineno, st.col_offset)] + ast.unparse(kept) + line[char_col(st.lineno, st.end_col_offset):]
        return {"fix_line": st.lineno, "fix_was": line, "fix_repl": repl}
    # In an import over lines, one that is alone on its line goes with its line.
    ln = getattr(alias, "lineno", 0)
    if ln and ln != st.lineno and ln != st.end_lineno and \
            re.fullmatch(r"\s*[\w.]+(\s+as\s+\w+)?\s*,?\s*(#.*)?", lines[ln - 1]):
        return remove_lines(ln, ln, None)
    return None

for name, (st, alias, full_mod) in imported_names.items():
    if name in used_names or name.startswith("_"):
        continue
    if isinstance(st, ast.ImportFrom) and st.module == "__future__":
        continue
    if id(parents.get(id(st))) in class_bodies or has_alternative(st, name):
        continue  # an attribute of the class; or one of two ways to have it
    if alias.asname is not None and alias.asname == alias.name.rsplit(".", 1)[-1] and \
            (isinstance(st, ast.ImportFrom) or alias.asname == alias.name):
        continue  # import x as x says it is there to be imported from here
    ln = getattr(alias, "lineno", st.lineno)
    diag = {
        "code": "PY-IMPORT", "severity": "warning",
        "message": f"imported '{full_mod}' is unused",
        "line": ln, "col": getattr(alias, "col_offset", st.col_offset) + 1,
    }
    fix = unused_import_fix(st, alias)
    if fix:
        diag["fix_title"] = f"Remove unused import '{full_mod}'"
        diag.update(fix)
    out["diags"].append(diag)

# Scope-aware undefined name & unused local checks
try:
    mod_bound, _, _, _ = collect_scope_decls(tree.body)
    mod_env = set(mod_bound.keys()) | builtin_allow
    # What a function declares global and binds is bound in the module.
    for node in ast.walk(tree):
        if isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef, ast.ClassDef)):
            fbound, _, fglobals, _ = collect_scope_decls(node.body)
            mod_env |= fglobals & set(fbound)

    def opens_module():
        """Reports whether the module binds names that cannot be seen: through globals(), exec or
        enum's _convert_ and global_enum."""
        for node in ast.walk(tree):
            if isinstance(node, ast.Call):
                f = node.func
                if isinstance(f, ast.Attribute) and f.attr in ("update", "setdefault", "__setitem__") and \
                        isinstance(f.value, ast.Call) and isinstance(f.value.func, ast.Name) and \
                        f.value.func.id in ("globals", "vars", "locals") and not f.value.args:
                    return True
                if isinstance(f, ast.Attribute) and f.attr in ("_convert_", "_convert", "global_enum"):
                    return True
                if isinstance(f, ast.Name) and f.id in ("exec", "global_enum"):
                    return True
            elif isinstance(node, ast.Subscript) and isinstance(node.ctx, ast.Store) and \
                    isinstance(node.value, ast.Call) and isinstance(node.value.func, ast.Name) and \
                    node.value.func.id in ("globals", "vars", "locals"):
                return True
            elif isinstance(node, (ast.FunctionDef, ast.ClassDef)):
                for dec in node.decorator_list:
                    if isinstance(dec, (ast.Name, ast.Attribute)) and (getattr(dec, "id", "") or getattr(dec, "attr", "")) == "global_enum":
                        return True
        return False
    open_module = opens_module()

    def catches_name_error(handler):
        t = handler.type
        if t is None:
            return True
        names = t.elts if isinstance(t, ast.Tuple) else [t]
        return any(getattr(n, "id", "") == "NameError" for n in names)

    # Names read in a try that catches NameError may well not be there: that is what it is for.
    guarded = set()
    for node in ast.walk(tree):
        if isinstance(node, ast.Try) and any(catches_name_error(h) for h in node.handlers):
            for st in node.body:
                for n in ast.walk(st):
                    if isinstance(n, ast.Name):
                        guarded.add(id(n))

    def type_param_names(node):
        return {tp.name for tp in getattr(node, "type_params", []) or []}

    def check_expr_scope(expr, env_stack, read_trackers):
        if expr is None:
            return
        if isinstance(expr, ast.Name):
            if isinstance(expr.ctx, (ast.Load, ast.Del)):
                for rt in read_trackers:
                    rt.add(expr.id)
                if not has_star_import and not open_module and id(expr) not in guarded and not any(expr.id in s for s in env_stack):
                    out["diags"].append({
                        "code": "PY-UNDEF", "severity": "error",
                        "message": f"undefined name '{expr.id}'",
                        "line": expr.lineno, "col": expr.col_offset + 1,
                    })
            return
        if isinstance(expr, ast.Lambda):
            pnames = set()
            for a in getattr(expr.args, "posonlyargs", []) + expr.args.args + expr.args.kwonlyargs:
                pnames.add(a.arg)
            if expr.args.vararg: pnames.add(expr.args.vararg.arg)
            if expr.args.kwarg: pnames.add(expr.args.kwarg.arg)
            for d in list(expr.args.defaults) + [x for x in expr.args.kw_defaults if x is not None]:
                check_expr_scope(d, env_stack, read_trackers)
            check_expr_scope(expr.body, env_stack + [pnames], read_trackers)
            return
        if isinstance(expr, (ast.ListComp, ast.SetComp, ast.DictComp, ast.GeneratorExp)):
            comp_env = set()
            for gen in expr.generators:
                check_expr_scope(gen.iter, env_stack + [comp_env], read_trackers)
                ns = []
                collect_target_names(gen.target, ns)
                for n in ns:
                    comp_env.add(n.id)
                for cond in gen.ifs:
                    check_expr_scope(cond, env_stack + [comp_env], read_trackers)
            if isinstance(expr, ast.DictComp):
                check_expr_scope(expr.key, env_stack + [comp_env], read_trackers)
                check_expr_scope(expr.value, env_stack + [comp_env], read_trackers)
            else:
                check_expr_scope(expr.elt, env_stack + [comp_env], read_trackers)
            return
        if isinstance(expr, ast.NamedExpr):
            check_expr_scope(expr.value, env_stack, read_trackers)
            return
        for ch in ast.iter_child_nodes(expr):
            check_expr_scope(ch, env_stack, read_trackers)

    def calls_locals(fn):
        return any(isinstance(n, ast.Call) and isinstance(n.func, ast.Name) and n.func.id in ("locals", "vars") and not n.args
                   for n in ast.walk(fn))

    def check_stmts_scope(stmts, env_stack, read_trackers, is_func=False, class_scope_idx=-1, uses_locals=False):
        bound, locals_assign, gnames, nnames = collect_scope_decls(stmts)
        cur_env = set(bound.keys()) | gnames if env_stack else set(mod_env)
        next_stack = env_stack + [cur_env] if env_stack else [mod_env]
        local_reads = set()
        next_trackers = read_trackers + [local_reads]

        for st in stmts:
            if isinstance(st, (ast.FunctionDef, ast.AsyncFunctionDef)):
                for dec in st.decorator_list:
                    check_expr_scope(dec, next_stack, next_trackers)
                for d in list(st.args.defaults) + [x for x in st.args.kw_defaults if x is not None]:
                    check_expr_scope(d, next_stack, next_trackers)
                typed_stack = next_stack + [type_param_names(st)]
                args = getattr(st.args, "posonlyargs", []) + st.args.args + st.args.kwonlyargs
                for a in args + [x for x in (st.args.vararg, st.args.kwarg) if x is not None]:
                    if a.annotation is not None: check_expr_scope(a.annotation, typed_stack, next_trackers)
                if st.returns is not None: check_expr_scope(st.returns, typed_stack, next_trackers)
                pnames = {a.arg for a in args}
                if st.args.vararg: pnames.add(st.args.vararg.arg)
                if st.args.kwarg: pnames.add(st.args.kwarg.arg)
                for n in ast.walk(st):
                    if isinstance(n, ast.Nonlocal):
                        for rt in next_trackers:
                            rt.update(n.names)  # the cell is shared, which is a use
                fn_stack = list(next_stack)
                if 0 <= class_scope_idx < len(fn_stack):
                    fn_stack = fn_stack[:class_scope_idx] + fn_stack[class_scope_idx+1:]
                    pnames.add("__class__")  # what super() uses
                check_stmts_scope(st.body, fn_stack + [type_param_names(st), pnames], next_trackers, is_func=True, class_scope_idx=-1,
                                  uses_locals=calls_locals(st))
            elif isinstance(st, ast.ClassDef):
                typed_stack = next_stack + [type_param_names(st)]
                for b in st.bases: check_expr_scope(b, typed_stack, next_trackers)
                for kw in st.keywords: check_expr_scope(kw.value, typed_stack, next_trackers)
                for dec in st.decorator_list: check_expr_scope(dec, next_stack, next_trackers)
                cbound, _, _, _ = collect_scope_decls(st.body)
                c_idx = len(typed_stack)
                check_stmts_scope(st.body, typed_stack + [set(cbound.keys()) | {"__module__", "__qualname__"}], next_trackers,
                                  is_func=False, class_scope_idx=c_idx)
            elif hasattr(ast, "TypeAlias") and isinstance(st, ast.TypeAlias):
                check_expr_scope(st.value, next_stack + [type_param_names(st)], next_trackers)
            elif hasattr(ast, "Match") and isinstance(st, ast.Match):
                check_expr_scope(st.subject, next_stack, next_trackers)
                for case in st.cases:
                    pat_names = set()
                    for pn in ast.walk(case.pattern):
                        if hasattr(ast, "MatchAs") and isinstance(pn, ast.MatchAs) and pn.name:
                            pat_names.add(pn.name)
                        elif hasattr(ast, "MatchStar") and isinstance(pn, ast.MatchStar) and pn.name:
                            pat_names.add(pn.name)
                        elif hasattr(ast, "MatchMapping") and isinstance(pn, ast.MatchMapping) and pn.rest:
                            pat_names.add(pn.rest)
                    if case.guard is not None:
                        check_expr_scope(case.guard, next_stack + [pat_names], next_trackers)
                    check_stmts_scope(case.body, next_stack + [pat_names], next_trackers, is_func=False, class_scope_idx=class_scope_idx)
            else:
                if isinstance(st, ast.AugAssign) and isinstance(st.target, ast.Name):
                    for rt in next_trackers:
                        rt.add(st.target.id)  # x += 1 reads x
                for ch in ast.iter_child_nodes(st):
                    if isinstance(ch, ast.stmt):
                        check_stmts_scope([ch], next_stack, next_trackers, is_func=False, class_scope_idx=class_scope_idx)
                    elif isinstance(ch, ast.expr):
                        check_expr_scope(ch, next_stack, next_trackers)
                    else:
                        for sub in ast.iter_child_nodes(ch):
                            if isinstance(sub, ast.stmt):
                                check_stmts_scope([sub], next_stack, next_trackers, is_func=False, class_scope_idx=class_scope_idx)
                            elif isinstance(sub, ast.expr):
                                check_expr_scope(sub, next_stack, next_trackers)

        if is_func and not uses_locals:
            seen_unused = set()
            for nm, ln, col in locals_assign:
                if nm.startswith("_") or nm in gnames or nm in nnames or nm in local_reads or nm in seen_unused:
                    continue
                seen_unused.add(nm)
                out["diags"].append({
                    "code": "PY-UNUSED", "severity": "warning",
                    "message": f"local variable '{nm}' is assigned to but never used",
                    "line": ln, "col": col,
                })

    check_stmts_scope(tree.body, [], [])

    def scope_nodes(body):
        """Yields the nodes of a scope, but not those of the functions, classes, lambdas and
        comprehensions in it, which are scopes of their own."""
        todo = list(body)
        while todo:
            node = todo.pop()
            yield node
            if isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef)):
                todo += node.decorator_list + node.args.defaults + [d for d in node.args.kw_defaults if d is not None]
            elif isinstance(node, ast.ClassDef):
                todo += node.decorator_list + node.bases + [k.value for k in node.keywords]
            elif not isinstance(node, (ast.Lambda, ast.ListComp, ast.SetComp, ast.DictComp, ast.GeneratorExp)):
                todo += list(ast.iter_child_nodes(node))

    # The name except ... as e binds is deleted at the end of its block: read after it, it is not there.
    for scope in [tree] + [n for n in ast.walk(tree) if isinstance(n, (ast.FunctionDef, ast.AsyncFunctionDef))]:
        nodes = list(scope_nodes(scope.body))
        handlers = {}
        for n in nodes:
            if isinstance(n, ast.ExceptHandler) and n.name:
                handlers.setdefault(n.name, []).append(n)
        if not handlers:
            continue
        other = set()  # what binds otherwise
        if scope is not tree:
            a = scope.args
            other |= {x.arg for x in getattr(a, "posonlyargs", []) + a.args + a.kwonlyargs + [a.vararg, a.kwarg] if x}
        for n in nodes:
            if isinstance(n, ast.Name) and isinstance(n.ctx, ast.Store):
                other.add(n.id)
            elif isinstance(n, (ast.Import, ast.ImportFrom)):
                other |= {x.asname or x.name.split(".")[0] for x in n.names}
            elif isinstance(n, (ast.FunctionDef, ast.AsyncFunctionDef, ast.ClassDef)):
                other.add(n.name)
            elif isinstance(n, (ast.Global, ast.Nonlocal)):
                other |= set(n.names)
            elif hasattr(ast, "MatchAs") and isinstance(n, (ast.MatchAs, ast.MatchStar)) and n.name:
                other.add(n.name)
            elif hasattr(ast, "MatchMapping") and isinstance(n, ast.MatchMapping) and n.rest:
                other.add(n.rest)
        for name, hs in handlers.items():
            if name in other or has_star_import or open_module:
                continue
            inside = {id(x) for h in hs for st in h.body for x in ast.walk(st)}
            for n in nodes:
                if isinstance(n, ast.Name) and n.id == name and isinstance(n.ctx, (ast.Load, ast.Del)) and \
                        id(n) not in inside and id(n) not in guarded:
                    out["diags"].append({
                        "code": "PY-UNDEF", "severity": "error",
                        "message": f"undefined name '{name}': except deletes it at the end of its block",
                        "line": n.lineno, "col": n.col_offset + 1,
                    })

    # An exception bound by except ... as e and not used.
    for node in ast.walk(tree):
        if isinstance(node, ast.ExceptHandler) and node.name and not node.name.startswith("_"):
            if not any(isinstance(n, ast.Name) and n.id == node.name and isinstance(n.ctx, (ast.Load, ast.Del))
                       for st in node.body for n in ast.walk(st)):
                out["diags"].append({
                    "code": "PY-UNUSED", "severity": "warning",
                    "message": f"local variable '{node.name}' is assigned to but never used",
                    "line": node.lineno, "col": node.col_offset + 1,
                })

    # 5. PEP 484 static type-annotation checker (PY-TYPE):
    # Checks annotated assignments, parameter defaults, return types, and calls to annotated functions.
    BASE_TYPE_MAP = {
        "int": {"int"},
        "float": {"float", "int"},
        "str": {"str"},
        "bool": {"bool"},
        "bytes": {"bytes"},
        "list": {"list"}, "List": {"list"}, "Sequence": {"list", "tuple"}, "Iterable": {"list", "tuple", "set", "dict"},
        "dict": {"dict"}, "Dict": {"dict"}, "Mapping": {"dict"},
        "set": {"set"}, "Set": {"set"},
        "tuple": {"tuple"}, "Tuple": {"tuple"},
        "None": {"None"},
    }
    BUILTIN_RET_TYPES = {
        "len": "int", "int": "int", "float": "float", "str": "str", "bool": "bool",
        "bytes": "bytes", "list": "list", "dict": "dict", "set": "set", "tuple": "tuple",
        "ord": "int", "chr": "str", "hex": "str", "bin": "str", "oct": "str",
    }

    def fmt_ann(node):
        if node is None:
            return "Any"
        try:
            return ast.unparse(node)
        except Exception:
            return "annotated"

    def parse_ann(node):
        if node is None:
            return None
        if isinstance(node, ast.Constant) and node.value is None:
            return {"None"}
        if isinstance(node, ast.Name):
            if node.id in ("Any", "object"):
                return None
            return set(BASE_TYPE_MAP[node.id]) if node.id in BASE_TYPE_MAP else None
        if isinstance(node, ast.Subscript):
            base_id = node.value.id if isinstance(node.value, ast.Name) else (node.value.attr if isinstance(node.value, ast.Attribute) else "")
            if base_id == "Optional":
                inner = parse_ann(node.slice)
                return (inner | {"None"}) if inner is not None else None
            if base_id == "Union":
                elts = node.slice.elts if isinstance(node.slice, ast.Tuple) else [node.slice]
                acc = set()
                for e in elts:
                    p = parse_ann(e)
                    if p is None:
                        return None
                    acc |= p
                return acc
            return set(BASE_TYPE_MAP[base_id]) if base_id in BASE_TYPE_MAP else None
        if isinstance(node, ast.BinOp) and isinstance(node.op, ast.BitOr):
            l = parse_ann(node.left)
            r = parse_ann(node.right)
            if l is not None and r is not None:
                return l | r
        return None

    def infer_py_type(expr, tenv, fn_returns):
        if expr is None:
            return "None"
        if isinstance(expr, ast.Constant):
            v = expr.value
            if v is None:
                return "None"
            if isinstance(v, bool):
                return "bool"
            if isinstance(v, int):
                return "int"
            if isinstance(v, float):
                return "float"
            if isinstance(v, str):
                return "str"
            if isinstance(v, bytes):
                return "bytes"
            return None
        if isinstance(expr, ast.JoinedStr):
            return "str"
        if isinstance(expr, (ast.List, ast.ListComp)):
            return "list"
        if isinstance(expr, (ast.Dict, ast.DictComp)):
            return "dict"
        if isinstance(expr, (ast.Set, ast.SetComp)):
            return "set"
        if isinstance(expr, ast.Tuple):
            return "tuple"
        if isinstance(expr, ast.Compare):
            return "bool"
        if isinstance(expr, ast.UnaryOp):
            if isinstance(expr.op, ast.Not):
                return "bool"
            if isinstance(expr.op, (ast.UAdd, ast.USub)):
                return infer_py_type(expr.operand, tenv, fn_returns)
        if isinstance(expr, ast.BinOp):
            lt = infer_py_type(expr.left, tenv, fn_returns)
            rt = infer_py_type(expr.right, tenv, fn_returns)
            if isinstance(expr.op, ast.Div) and lt in ("int", "float") and rt in ("int", "float"):
                return "float"
            if isinstance(expr.op, (ast.Add, ast.Sub, ast.Mult, ast.FloorDiv, ast.Mod, ast.Pow)):
                if lt == "int" and rt == "int":
                    return "int"
                if lt in ("int", "float") and rt in ("int", "float"):
                    return "float"
                if isinstance(expr.op, ast.Add) and lt == "str" and rt == "str":
                    return "str"
        if isinstance(expr, ast.Name):
            return tenv.get(expr.id)
        if isinstance(expr, ast.Call) and isinstance(expr.func, ast.Name):
            fn_id = expr.func.id
            if fn_id in BUILTIN_RET_TYPES:
                return BUILTIN_RET_TYPES[fn_id]
            if fn_id in fn_returns:
                return fn_returns[fn_id]
        return None

    fn_sigs = {}
    fn_returns = {}
    for node in tree.body:
        if isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef)):
            params = []
            for a in getattr(node.args, "posonlyargs", []) + node.args.args:
                params.append((a.arg, parse_ann(a.annotation), fmt_ann(a.annotation)))
            kw_map = {}
            for a in node.args.kwonlyargs:
                kw_map[a.arg] = (parse_ann(a.annotation), fmt_ann(a.annotation))
            fn_sigs[node.name] = (params, kw_map)
            ret_allowed = parse_ann(node.returns)
            if ret_allowed and len(ret_allowed) == 1:
                fn_returns[node.name] = next(iter(ret_allowed))
            elif ret_allowed == {"float", "int"}:
                fn_returns[node.name] = "float"

    def check_calls_in_expr(expr, tenv):
        if expr is None:
            return
        for sub in ast.walk(expr):
            if isinstance(sub, ast.Call) and isinstance(sub.func, ast.Name) and sub.func.id in fn_sigs:
                fn_name = sub.func.id
                pos_params, kw_params = fn_sigs[fn_name]
                for idx_arg, arg_expr in enumerate(sub.args):
                    if idx_arg >= len(pos_params):
                        break
                    p_name, p_allowed, p_str = pos_params[idx_arg]
                    actual = infer_py_type(arg_expr, tenv, fn_returns)
                    if p_allowed is not None and actual is not None and actual not in p_allowed:
                        out["diags"].append({
                            "code": "PY-TYPE", "severity": "error",
                            "message": f"argument '{p_name}' to '{fn_name}()' has type '{actual}', expected '{p_str}'",
                            "line": getattr(arg_expr, "lineno", sub.lineno),
                            "col": getattr(arg_expr, "col_offset", sub.col_offset) + 1,
                        })
                for kw in sub.keywords:
                    if kw.arg is None:
                        continue
                    p_info = kw_params.get(kw.arg)
                    if p_info is None:
                        for pn, pa, ps in pos_params:
                            if pn == kw.arg:
                                p_info = (pa, ps)
                                break
                    if p_info is not None:
                        p_allowed, p_str = p_info
                        actual = infer_py_type(kw.value, tenv, fn_returns)
                        if p_allowed is not None and actual is not None and actual not in p_allowed:
                            out["diags"].append({
                                "code": "PY-TYPE", "severity": "error",
                                "message": f"keyword argument '{kw.arg}' to '{fn_name}()' has type '{actual}', expected '{p_str}'",
                                "line": getattr(kw.value, "lineno", sub.lineno),
                                "col": getattr(kw.value, "col_offset", sub.col_offset) + 1,
                            })

    def check_pep484_block(stmts, tenv, ann_vars, ret_spec=None):
        for st in stmts:
            if isinstance(st, ast.AnnAssign):
                check_calls_in_expr(st.value, tenv)
                allowed = parse_ann(st.annotation)
                ann_str = fmt_ann(st.annotation)
                actual = infer_py_type(st.value, tenv, fn_returns) if st.value is not None else None
                if isinstance(st.target, ast.Name):
                    nm = st.target.id
                    if allowed is not None:
                        ann_vars[nm] = (allowed, ann_str)
                        non_none = [t for t in allowed if t != "None"]
                        if len(non_none) == 1:
                            tenv[nm] = non_none[0]
                    elif actual is not None:
                        tenv[nm] = actual
                    if allowed is not None and actual is not None and actual not in allowed:
                        out["diags"].append({
                            "code": "PY-TYPE", "severity": "error",
                            "message": f"type mismatch: cannot assign '{actual}' to '{nm}: {ann_str}'",
                            "line": st.lineno, "col": st.col_offset + 1,
                        })
            elif isinstance(st, ast.Assign):
                check_calls_in_expr(st.value, tenv)
                actual = infer_py_type(st.value, tenv, fn_returns)
                if len(st.targets) == 1 and isinstance(st.targets[0], ast.Name):
                    nm = st.targets[0].id
                    if nm in ann_vars:
                        allowed, ann_str = ann_vars[nm]
                        if actual is not None and actual not in allowed:
                            out["diags"].append({
                                "code": "PY-TYPE", "severity": "error",
                                "message": f"type mismatch: cannot assign '{actual}' to '{nm}: {ann_str}'",
                                "line": st.lineno, "col": st.col_offset + 1,
                            })
                    elif actual is not None:
                        tenv[nm] = actual
            elif isinstance(st, (ast.FunctionDef, ast.AsyncFunctionDef)):
                pos_args = getattr(st.args, "posonlyargs", []) + st.args.args
                n_def = len(st.args.defaults)
                for idx_d, d_val in enumerate(st.args.defaults):
                    check_calls_in_expr(d_val, tenv)
                    arg_node = pos_args[len(pos_args) - n_def + idx_d]
                    p_allowed = parse_ann(arg_node.annotation)
                    p_str = fmt_ann(arg_node.annotation)
                    d_type = infer_py_type(d_val, tenv, fn_returns)
                    if p_allowed is not None and d_type is not None and d_type not in p_allowed:
                        out["diags"].append({
                            "code": "PY-TYPE", "severity": "error",
                            "message": f"default value for parameter '{arg_node.arg}: {p_str}' has incompatible type '{d_type}'",
                            "line": getattr(d_val, "lineno", st.lineno),
                            "col": getattr(d_val, "col_offset", st.col_offset) + 1,
                        })
                fn_tenv = dict(tenv)
                fn_ann = {}
                for a in pos_args + st.args.kwonlyargs:
                    pa = parse_ann(a.annotation)
                    if pa is not None:
                        fn_ann[a.arg] = (pa, fmt_ann(a.annotation))
                        non_none = [t for t in pa if t != "None"]
                        if len(non_none) == 1:
                            fn_tenv[a.arg] = non_none[0]
                        elif pa == {"float", "int"}:
                            fn_tenv[a.arg] = "float"
                fn_ret_spec = None
                if st.returns is not None:
                    ra = parse_ann(st.returns)
                    if ra is not None:
                        fn_ret_spec = (st.name, ra, fmt_ann(st.returns))
                check_pep484_block(st.body, fn_tenv, fn_ann, ret_spec=fn_ret_spec)
            elif isinstance(st, ast.Return):
                check_calls_in_expr(st.value, tenv)
                if ret_spec is not None:
                    fn_name, r_allowed, r_str = ret_spec
                    r_type = "None" if st.value is None else infer_py_type(st.value, tenv, fn_returns)
                    if r_type is not None and r_type not in r_allowed:
                        out["diags"].append({
                            "code": "PY-TYPE", "severity": "error",
                            "message": f"return type '{r_type}' is incompatible with declared return type '{r_str}' of '{fn_name}()'",
                            "line": st.lineno, "col": st.col_offset + 1,
                        })
            elif isinstance(st, ast.ClassDef):
                check_pep484_block(st.body, dict(tenv), {}, ret_spec=None)
            else:
                for ch in ast.iter_child_nodes(st):
                    if isinstance(ch, ast.expr):
                        check_calls_in_expr(ch, tenv)
                    elif isinstance(ch, ast.stmt):
                        check_pep484_block([ch], tenv, ann_vars, ret_spec=ret_spec)

    check_pep484_block(tree.body, {}, {})
except Exception:
    pass

# What flake8, ruff and pylint call these problems, for comments that silence them.
NOQA_CODES = {"PY-IMPORT": "F401", "PY-UNUSED": "F841", "PY-UNDEF": "F821", "PY-WARN02": "E722", "PY-WARN01": "B006"}
PYLINT_CODES = {
    "PY-IMPORT": ("unused-import", "w0611"), "PY-UNUSED": ("unused-variable", "w0612"),
    "PY-UNDEF": ("undefined-variable", "e0602"), "PY-WARN02": ("bare-except", "w0702"),
    "PY-WARN01": ("dangerous-default-value", "w0102"),
}

def silenced(d):
    """Reports whether the line of diagnostic d says # noqa or # pylint: disable= for its problem."""
    ln = d.get("line", 0)
    if not 1 <= ln <= len(lines):
        return False
    text = lines[ln - 1]
    m = re.search(r"#\s*noqa(?::\s*([\w\s,]+))?", text, re.I)
    if m and (not m.group(1) or NOQA_CODES.get(d["code"], d["code"]) in re.split(r"[\s,]+", m.group(1).upper())):
        return True
    m = re.search(r"#\s*pylint:\s*disable\s*=\s*([\w\s,-]+)", text, re.I)
    return bool(m) and any(c in re.split(r"[\s,]+", m.group(1).lower()) for c in PYLINT_CODES.get(d["code"], ()) + ("all",))

out["diags"] = [d for d in out["diags"] if not silenced(d)]
print(json.dumps(out))
