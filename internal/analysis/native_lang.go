package analysis

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"charm-ide/internal/platform"
)

// NativeASTSpan describes an enclosing language construct (function, class, if, for, while, try, struct, label).
type NativeASTSpan struct {
	Kind      string `json:"kind"` // "func", "class", "if", "for", "while", "try", "with", "struct", "label"
	Name      string `json:"name"`
	StartLine int    `json:"start_line"` // 1-indexed
	EndLine   int    `json:"end_line"`   // 1-indexed inclusive
	HasElse   bool   `json:"has_else,omitempty"`
}

type pyASTSymbol struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Receiver  string `json:"receiver"`
	Signature string `json:"signature"`
	Doc       string `json:"doc"`
	Line      int    `json:"line"`
	Col       int    `json:"col"`
	EndLine   int    `json:"end_line"`
}

type pyASTDiag struct {
	Code     string `json:"code"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
	Line     int    `json:"line"`
	Col      int    `json:"col"`
	FixTitle string `json:"fix_title,omitempty"`
	FixLine  int    `json:"fix_line,omitempty"`
	FixRepl  string `json:"fix_repl,omitempty"`
}

type pyASTResult struct {
	Symbols []pyASTSymbol   `json:"symbols"`
	Diags   []pyASTDiag     `json:"diags"`
	Spans   []NativeASTSpan `json:"spans"`
	Imports []string        `json:"imports"`
}

var (
	nativeCacheMu sync.RWMutex
	pyASTCache    = make(map[string]*pyASTResult)
	cDiagCache    = make(map[string][]Diagnostic)
	asmDiagCache  = make(map[string][]Diagnostic)
)

func contentHashKey(tag, filePath, src string) string {
	h := sha256.Sum256([]byte(tag + "\x00" + filePath + "\x00" + src))
	return hex.EncodeToString(h[:16])
}

// ResolveNativeTool locates an installed OS binary (python3, gcc/clang, as, ld, objdump, nm, clang-format, black, ruff).
func ResolveNativeTool(name string) string {
	return platform.ResolveTool(name)
}

// ResetNativeToolCache clears cached tool lookups (e.g. after user installs toolchain).
func ResetNativeToolCache() {
	platform.ResetCaches()
}

// --- Real Python AST Analysis (live `python3` stdlib `ast` module) ---

const pyASTInspectorScript = `
import ast, builtins, json, sys

src = sys.stdin.read()
lines = src.splitlines()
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
        if isinstance(node, (ast.Lambda, ast.ListComp, ast.SetComp, ast.DictComp, ast.GeneratorExp)):
            return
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
                    locals_assign.append((n.id, n.lineno, n.col_offset + 1))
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
            locals_assign.append((node.target.id, node.target.lineno, node.target.col_offset + 1))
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
    "__name__", "__file__", "__doc__", "__package__", "__spec__",
    "__builtins__", "__cached__", "__annotations__", "__all__",
}

def walk_node(node, class_name=""):
    global has_star_import
    for child in ast.iter_child_nodes(node):
        if isinstance(child, ast.Import):
            for alias in child.names:
                bound = alias.asname or alias.name.split(".")[0]
                imported_names[bound] = (child.lineno, alias.name)
                assigned_names.add(bound)
                out["imports"].append(alias.name)
        elif isinstance(child, ast.ImportFrom):
            mod = child.module or ""
            for alias in child.names:
                if alias.name == "*":
                    has_star_import = True
                    continue
                bound = alias.asname or alias.name
                imported_names[bound] = (child.lineno, f"{mod}.{alias.name}" if mod else alias.name)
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
                    raw_ln = lines[h.lineno - 1] if 0 <= h.lineno - 1 < len(lines) else "except:"
                    indent = raw_ln[:len(raw_ln) - len(raw_ln.lstrip())]
                    out["diags"].append({
                        "code": "PY-WARN02", "severity": "warning",
                        "message": "bare except: catches KeyboardInterrupt/SystemExit; use except Exception:",
                        "line": h.lineno, "col": h.col_offset + 1,
                        "fix_title": "Replace bare 'except:' with 'except Exception:'",
                        "fix_line": h.lineno,
                        "fix_repl": indent + "except Exception:",
                    })
        elif isinstance(child, (ast.With, ast.AsyncWith)):
            out["spans"].append({
                "kind": "with", "name": "with",
                "start_line": child.lineno,
                "end_line": getattr(child, "end_lineno", child.lineno) or child.lineno,
            })
        walk_node(child, class_name)

walk_node(tree)

for node in ast.walk(tree):
    if isinstance(node, ast.Name) and isinstance(node.ctx, ast.Load):
        used_names.add(node.id)

for name, (ln, full_mod) in imported_names.items():
    if name not in used_names and not name.startswith("_"):
        out["diags"].append({
            "code": "PY-IMPORT", "severity": "warning",
            "message": f"imported '{full_mod}' is unused",
            "line": ln, "col": 1,
            "fix_title": f"Remove unused import '{full_mod}'",
            "fix_line": ln,
            "fix_repl": "",
        })

# Scope-aware undefined name & unused local checks
try:
    mod_bound, _, _, _ = collect_scope_decls(tree.body)
    mod_env = set(mod_bound.keys()) | builtin_allow

    def check_expr_scope(expr, env_stack, read_trackers):
        if expr is None:
            return
        if isinstance(expr, ast.Name):
            if isinstance(expr.ctx, (ast.Load, ast.Del)):
                for rt in read_trackers:
                    rt.add(expr.id)
                if not has_star_import and not any(expr.id in s for s in env_stack):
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

    def check_stmts_scope(stmts, env_stack, read_trackers, is_func=False, class_scope_idx=-1):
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
                for a in getattr(st.args, "posonlyargs", []) + st.args.args + st.args.kwonlyargs:
                    if a.annotation is not None: check_expr_scope(a.annotation, next_stack, next_trackers)
                if st.returns is not None: check_expr_scope(st.returns, next_stack, next_trackers)
                pnames = {a.arg for a in getattr(st.args, "posonlyargs", []) + st.args.args + st.args.kwonlyargs}
                if st.args.vararg: pnames.add(st.args.vararg.arg)
                if st.args.kwarg: pnames.add(st.args.kwarg.arg)
                fn_stack = list(next_stack)
                if 0 <= class_scope_idx < len(fn_stack):
                    fn_stack = fn_stack[:class_scope_idx] + fn_stack[class_scope_idx+1:]
                check_stmts_scope(st.body, fn_stack + [pnames], next_trackers, is_func=True, class_scope_idx=-1)
            elif isinstance(st, ast.ClassDef):
                for b in st.bases: check_expr_scope(b, next_stack, next_trackers)
                for kw in st.keywords: check_expr_scope(kw.value, next_stack, next_trackers)
                for dec in st.decorator_list: check_expr_scope(dec, next_stack, next_trackers)
                cbound, _, _, _ = collect_scope_decls(st.body)
                c_idx = len(next_stack)
                check_stmts_scope(st.body, next_stack + [set(cbound.keys())], next_trackers, is_func=False, class_scope_idx=c_idx)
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

        if is_func:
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

print(json.dumps(out))
`

// LookupCachedPythonAST returns cached Python AST results if available without spawning python3.
func LookupCachedPythonAST(filePath, src string) (res *pyASTResult, ok bool) {
	key := contentHashKey("pyast", filePath, src)
	nativeCacheMu.RLock()
	cached, found := pyASTCache[key]
	nativeCacheMu.RUnlock()
	return cached, found
}

// LookupCachedNativeDiagnostics returns cached C, Python, or ASM diagnostics without spawning an external compiler/process.
// Returns (diags, true) on cache hit, or (nil, false) on cache miss.
func LookupCachedNativeDiagnostics(filePath, src string) ([]Diagnostic, bool) {
	switch DetectLang(filePath) {
	case LangPython:
		res, ok := LookupCachedPythonAST(filePath, src)
		if !ok || res == nil {
			return nil, false
		}
		return pyResToDiags(filePath, res), true
	case LangC:
		key := contentHashKey("gccdiag", filePath, src)
		nativeCacheMu.RLock()
		cached, ok := cDiagCache[key]
		nativeCacheMu.RUnlock()
		return cached, ok
	case LangASM:
		key := contentHashKey("gasdiag", filePath, src)
		nativeCacheMu.RLock()
		cached, ok := asmDiagCache[key]
		nativeCacheMu.RUnlock()
		return cached, ok
	default:
		return AnalyzeFile(filePath, src), true
	}
}

// LookupCachedFileSymbols returns symbols for filePath without blocking on an uncached python3 subprocess.
// For Python cache misses, it returns fast regex-extracted symbols and ok=false so callers can warm asynchronously.
func LookupCachedFileSymbols(filePath, src string) ([]Symbol, bool) {
	if DetectLang(filePath) != LangPython {
		return ExtractFileSymbols(filePath, src), true
	}
	res, ok := LookupCachedPythonAST(filePath, src)
	if !ok || res == nil {
		return extractPythonSymbols(filePath, src), false
	}
	return pyResToSymbols(filePath, src, res), true
}

// inspectPythonAST invokes the real `python3` stdlib `ast` module and caches the result by content hash.
func inspectPythonAST(filePath, src string) *pyASTResult {
	pyBin := ResolveNativeTool("python3")
	if pyBin == "" {
		return nil
	}
	key := contentHashKey("pyast", filePath, src)
	nativeCacheMu.RLock()
	if cached, ok := pyASTCache[key]; ok {
		nativeCacheMu.RUnlock()
		return cached
	}
	nativeCacheMu.RUnlock()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, pyBin, "-c", pyASTInspectorScript)
	cmd.Stdin = strings.NewReader(src)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return nil
	}
	var res pyASTResult
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
		return nil
	}

	nativeCacheMu.Lock()
	if len(pyASTCache) > 64 {
		pyASTCache = make(map[string]*pyASTResult)
	}
	pyASTCache[key] = &res
	nativeCacheMu.Unlock()
	return &res
}

// ExtractPythonSymbolsNative returns real Python AST symbols when python3 is available, falling back to regex.
func ExtractPythonSymbolsNative(filePath, src string) []Symbol {
	res := inspectPythonAST(filePath, src)
	if res == nil {
		return extractPythonSymbols(filePath, src)
	}
	return pyResToSymbols(filePath, src, res)
}

func pyResToSymbols(filePath, src string, res *pyASTResult) []Symbol {
	if len(res.Symbols) == 0 && len(res.Diags) > 0 && res.Diags[0].Code == "PY-SYNTAX" {
		// On syntax error, fall back to regex so Outline still renders while typing!
		return extractPythonSymbols(filePath, src)
	}
	out := make([]Symbol, 0, len(res.Symbols))
	for _, s := range res.Symbols {
		kind := SymFunc
		switch s.Kind {
		case "class":
			kind = SymClass
		case "method":
			kind = SymMethod
		case "const":
			kind = SymConst
		}
		out = append(out, Symbol{
			Name:      s.Name,
			Kind:      kind,
			Package:   "python",
			Receiver:  s.Receiver,
			Signature: s.Signature,
			Doc:       s.Doc,
			FilePath:  filePath,
			Line:      s.Line,
			Col:       s.Col,
		})
	}
	return out
}

// AnalyzePythonNative runs real `python3` AST analysis + QuickFixes (zero simulated regex fallback).
func AnalyzePythonNative(filePath, src string) []Diagnostic {
	res := inspectPythonAST(filePath, src)
	if res == nil {
		return nil
	}
	return pyResToDiags(filePath, res)
}

func pyResToDiags(filePath string, res *pyASTResult) []Diagnostic {
	out := make([]Diagnostic, 0, len(res.Diags))
	for _, d := range res.Diags {
		sev := SevWarning
		if d.Severity == "error" {
			sev = SevError
		} else if d.Severity == "info" {
			sev = SevInfo
		}
		diag := Diagnostic{
			Code:     d.Code,
			Severity: sev,
			Message:  d.Message,
			FilePath: filePath,
			Line:     d.Line,
			Col:      d.Col,
		}
		if d.FixTitle != "" && d.FixLine > 0 {
			diag.Fix = &QuickFix{
				Title:       d.FixTitle,
				Line:        d.FixLine,
				Replacement: d.FixRepl,
			}
		}
		out = append(out, diag)
	}
	return out
}

// PythonASTSpansAt returns all real Python AST enclosing constructs containing 1-indexed lineNum (innermost first).
func PythonASTSpansAt(filePath, src string, lineNum int) []NativeASTSpan {
	res := inspectPythonAST(filePath, src)
	if res == nil {
		return nil
	}
	var hits []NativeASTSpan
	for _, sp := range res.Spans {
		if sp.StartLine <= lineNum && lineNum <= sp.EndLine {
			hits = append(hits, sp)
		}
	}
	// Sort innermost first (smallest span length first)
	for i := 0; i < len(hits); i++ {
		for j := i + 1; j < len(hits); j++ {
			li := hits[i].EndLine - hits[i].StartLine
			lj := hits[j].EndLine - hits[j].StartLine
			if lj < li {
				hits[i], hits[j] = hits[j], hits[i]
			}
		}
	}
	return hits
}

// --- Real GCC Diagnostics (`gcc -fsyntax-only -Wall -Wextra -x c -`) ---

var reGCCDiag = regexp.MustCompile(`^(?:<stdin>|[^:\n]+):(\d+):(\d+):\s*(fatal error|error|warning):\s*(.+)$`)

var cHeaderHintMap = map[string]string{
	"printf": "<stdio.h>", "fprintf": "<stdio.h>", "sprintf": "<stdio.h>", "snprintf": "<stdio.h>",
	"puts": "<stdio.h>", "fgets": "<stdio.h>", "fopen": "<stdio.h>", "fclose": "<stdio.h>", "FILE": "<stdio.h>",
	"malloc": "<stdlib.h>", "calloc": "<stdlib.h>", "realloc": "<stdlib.h>", "free": "<stdlib.h>",
	"exit": "<stdlib.h>", "atoi": "<stdlib.h>", "strtol": "<stdlib.h>", "qsort": "<stdlib.h>",
	"strlen": "<string.h>", "strcmp": "<string.h>", "strncmp": "<string.h>", "strcpy": "<string.h>",
	"strncpy": "<string.h>", "memcpy": "<string.h>", "memmove": "<string.h>", "memset": "<string.h>",
	"uint8_t": "<stdint.h>", "uint16_t": "<stdint.h>", "uint32_t": "<stdint.h>", "uint64_t": "<stdint.h>",
	"int32_t": "<stdint.h>", "int64_t": "<stdint.h>", "uintptr_t": "<stdint.h>",
	"bool": "<stdbool.h>", "true": "<stdbool.h>", "false": "<stdbool.h>",
	"sqrt": "<math.h>", "pow": "<math.h>", "sin": "<math.h>", "cos": "<math.h>", "fabs": "<math.h>",
	"assert": "<assert.h>", "read": "<unistd.h>", "write": "<unistd.h>", "close": "<unistd.h>",
	"clock_gettime": "<time.h>", "time": "<time.h>",
}

// AnalyzeCNative runs real `gcc`/`clang` `-fsyntax-only -Wall -Wextra` via stdin pipe with content-hash caching.
func AnalyzeCNative(filePath, src string) []Diagnostic {
	gccBin, _ := platform.ResolveCCompiler()
	if gccBin == "" {
		return nil
	}
	key := contentHashKey("gccdiag", filePath, src)
	nativeCacheMu.RLock()
	if cached, ok := cDiagCache[key]; ok {
		nativeCacheMu.RUnlock()
		return cached
	}
	nativeCacheMu.RUnlock()

	args := []string{"-fsyntax-only", "-Wall", "-Wextra", "-fdiagnostics-color=never"}
	seenInc := make(map[string]bool)
	if dir := filepath.Dir(filePath); dir != "" && dir != "." {
		args = append(args, "-I", dir)
		seenInc[dir] = true
	}
	for _, incDir := range ProjectCIncludeDirsForFile(filePath) {
		if incDir != "" && !seenInc[incDir] {
			seenInc[incDir] = true
			args = append(args, "-I", incDir)
		}
	}
	args = append(args, "-x", "c", "-")

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, gccBin, args...)
	cmd.Stdin = strings.NewReader(src)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	_ = cmd.Run()

	var diags []Diagnostic
	seen := make(map[string]bool)
	lines := strings.Split(src, "\n")
	for _, raw := range strings.Split(stderr.String(), "\n") {
		m := reGCCDiag.FindStringSubmatch(strings.TrimSpace(raw))
		if len(m) != 5 {
			continue
		}
		ln, _ := strconv.Atoi(m[1])
		col, _ := strconv.Atoi(m[2])
		kind := m[3]
		msg := strings.TrimSpace(m[4])
		dedup := fmt.Sprintf("%d:%d:%s", ln, col, msg)
		if seen[dedup] {
			continue
		}
		seen[dedup] = true
		sev := SevWarning
		code := "GCC-WARN"
		if strings.Contains(kind, "error") {
			sev = SevError
			code = "GCC-ERR"
		}
		d := Diagnostic{
			Code:     code,
			Severity: sev,
			Message:  msg,
			FilePath: filePath,
			Line:     max(1, ln),
			Col:      max(1, col),
		}
		// Attach real QuickFix for missing standard #include
		for sym, hdr := range cHeaderHintMap {
			if (strings.Contains(msg, "'"+sym+"'") || strings.Contains(msg, "`"+sym+"'")) && !strings.Contains(src, "#include "+hdr) {
				firstLine := ""
				if len(lines) > 0 {
					firstLine = lines[0]
				}
				d.Fix = &QuickFix{
					Title:       fmt.Sprintf("Add `#include %s` at top of file", hdr),
					Line:        1,
					Replacement: fmt.Sprintf("#include %s\n%s", hdr, firstLine),
				}
				break
			}
		}
		diags = append(diags, d)
	}

	nativeCacheMu.Lock()
	if len(cDiagCache) > 64 {
		cDiagCache = make(map[string][]Diagnostic)
	}
	cDiagCache[key] = diags
	nativeCacheMu.Unlock()
	return diags
}

// --- Real GNU Assembler (`as`) Diagnostics ---

var reGASDiag = regexp.MustCompile(`^(?:\{standard input\}|[^:\n]+):(\d+):\s*(Error|Warning):\s*(.+)$`)

// AnalyzeAsmNative runs real GNU `as -o /dev/null` on the buffer with content-hash caching.
func AnalyzeAsmNative(filePath, src string) []Diagnostic {
	asBin := ResolveNativeTool("as")
	if asBin == "" {
		return nil
	}
	key := contentHashKey("gasdiag", filePath, src)
	nativeCacheMu.RLock()
	if cached, ok := asmDiagCache[key]; ok {
		nativeCacheMu.RUnlock()
		return cached
	}
	nativeCacheMu.RUnlock()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, asBin, "-o", os.DevNull, "--")
	cmd.Stdin = strings.NewReader(src)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	_ = cmd.Run()

	var diags []Diagnostic
	for _, raw := range strings.Split(stderr.String(), "\n") {
		m := reGASDiag.FindStringSubmatch(strings.TrimSpace(raw))
		if len(m) != 4 {
			continue
		}
		ln, _ := strconv.Atoi(m[1])
		sev := SevWarning
		code := "AS-WARN"
		if m[2] == "Error" {
			sev = SevError
			code = "AS-ERR"
		}
		diags = append(diags, Diagnostic{
			Code:     code,
			Severity: sev,
			Message:  strings.TrimSpace(m[3]),
			FilePath: filePath,
			Line:     max(1, ln),
			Col:      1,
		})
	}

	nativeCacheMu.Lock()
	if len(asmDiagCache) > 64 {
		asmDiagCache = make(map[string][]Diagnostic)
	}
	asmDiagCache[key] = diags
	nativeCacheMu.Unlock()
	return diags
}

// DisassembleNativeFile compiles C or assembles ASM into a temp object and runs real `objdump -d` / `llvm-objdump -d`.
func DisassembleNativeFile(filePath, src string) ([]string, string) {
	objdumpBin := ResolveNativeTool("objdump")
	if objdumpBin == "" {
		return []string{"objdump/llvm-objdump not installed — " + platform.InstallHint()}, "objdump missing"
	}
	lang := DetectLang(filePath)
	tmpDir, err := os.MkdirTemp("", "charm-disasm-*")
	if err != nil {
		return []string{"temp dir error: " + err.Error()}, "Disassembly failed"
	}
	defer os.RemoveAll(tmpDir)

	objPath := filepath.Join(tmpDir, "out.o")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	switch lang {
	case LangC:
		ccBin, ccName := platform.ResolveCCompiler()
		if ccBin == "" {
			return []string{"C compiler (gcc/clang) not installed — " + platform.InstallHint()}, "C compiler missing"
		}
		srcPath := filepath.Join(tmpDir, filepath.Base(filePath))
		_ = os.WriteFile(srcPath, []byte(src), 0644)
		cmd := exec.CommandContext(ctx, ccBin, "-c", "-g", "-O1", "-I", filepath.Dir(filePath), srcPath, "-o", objPath)
		if out, cerr := cmd.CombinedOutput(); cerr != nil {
			return strings.Split(strings.TrimSpace(string(out)), "\n"), ccName + " compile failed"
		}
	case LangASM:
		asBin := ResolveNativeTool("as")
		if asBin == "" {
			return []string{"Assembler (as) not installed — " + platform.InstallHint()}, "as missing"
		}
		srcPath := filepath.Join(tmpDir, filepath.Base(filePath))
		_ = os.WriteFile(srcPath, []byte(src), 0644)
		cmd := exec.CommandContext(ctx, asBin, "-g", srcPath, "-o", objPath)
		if out, aerr := cmd.CombinedOutput(); aerr != nil {
			return strings.Split(strings.TrimSpace(string(out)), "\n"), "as assemble failed"
		}
	default:
		return []string{"Disassembly is supported for C (.c) and Assembly (.s/.asm) files."}, "Unsupported language"
	}

	args := []string{"-d", "-S", objPath}
	if lang == LangASM {
		args = []string{"-d", objPath}
	}
	cmd := exec.CommandContext(ctx, objdumpBin, args...)
	out, oerr := cmd.CombinedOutput()
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	if oerr != nil {
		return lines, "objdump failed"
	}
	return lines, fmt.Sprintf("Disassembled %s (%s · %d lines)", filepath.Base(filePath), filepath.Base(objdumpBin), len(lines))
}
