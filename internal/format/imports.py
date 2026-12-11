"""Sorts the imports of the Python source on the standard input and removes the unused ones.

Only runs of imports without anything else between them are touched. The names of what is removed
go to the standard error output.
"""
import ast
import re
import sys

src = sys.stdin.buffer.read().decode("utf-8")
try:
    tree = ast.parse(src)
except SyntaxError as e:
    sys.exit("line %s: %s" % (e.lineno, e.msg))

lines = src.split("\n")
used = set()
exported = sys.argv[1] == "__init__.py"
for node in ast.walk(tree):
    if isinstance(node, ast.Name):
        used.add(node.id)
    elif isinstance(node, ast.Constant) and isinstance(node.value, str):
        used.update(re.findall(r"\w+", node.value))  # annotations and __all__
    elif isinstance(node, (ast.Import, ast.ImportFrom)) and node not in tree.body:
        pass

stdlib = getattr(sys, "stdlib_module_names", ())
removed = []


def bound(alias):
    return alias.asname or alias.name.split(".")[0]


def statements(node):
    """Returns what is left of an import as (group, sort key, text)."""
    future = isinstance(node, ast.ImportFrom) and node.module == "__future__"
    kept = []
    for a in node.names:
        explicit = a.asname is not None and a.asname == a.name  # import a as a: exported
        if future or exported or explicit or a.name == "*" or bound(a) in used or bound(a).startswith("_"):
            kept.append(a)
        else:
            removed.append(a.name)

    def text(a):
        return a.name + (" as " + a.asname if a.asname else "")

    if isinstance(node, ast.Import):
        return [(0 if a.name.split(".")[0] in stdlib else 1, 0, a.name.lower(), "import " + text(a)) for a in kept]
    if not kept:
        return []
    module = "." * node.level + (node.module or "")
    group = -1 if future else 2 if node.level else 0 if module.split(".")[0] in stdlib else 1
    names = sorted((text(a) for a in kept), key=str.lower)
    line = "from %s import %s" % (module, ", ".join(names))
    if len(line) > 88:
        line = "from %s import (\n%s)" % (module, "".join("    %s,\n" % n for n in names))
    return [(group, 1, module.lower(), line)]


def plain(node):
    """Reports whether an import has its lines for itself, without comments."""
    last = lines[node.end_lineno - 1]
    text = "\n".join(lines[node.lineno - 1 : node.end_lineno])
    return node.col_offset == 0 and node.end_col_offset == len(last.encode("utf-8").rstrip()) and "#" not in text


runs = []
for node in tree.body:
    if not (isinstance(node, (ast.Import, ast.ImportFrom)) and plain(node)):
        runs.append(None)
        continue
    if runs and runs[-1] and not "".join(lines[runs[-1][-1].end_lineno : node.lineno - 1]).strip():
        runs[-1].append(node)
    else:
        runs.append([node])

for run in reversed([r for r in runs if r]):
    stmts = sorted({s for node in run for s in statements(node)})
    out, group = [], None
    for s in stmts:
        if group is not None and s[0] != group:
            out.append("")
        group = s[0]
        out.append(s[3])
    end = run[-1].end_lineno
    if not out:
        while end < len(lines) and lines[end] == "" and run[0].lineno == 1:
            end += 1
    lines[run[0].lineno - 1 : end] = out

sys.stdout.buffer.write("\n".join(lines).encode("utf-8"))
sys.stderr.write("\n".join(sorted(removed)))
