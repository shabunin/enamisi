"""Cleans up whitespace of the Python source on the standard input, outside of strings."""
import ast
import io
import sys
import tokenize

src = sys.stdin.buffer.read().decode("utf-8")
try:
    before = ast.dump(ast.parse(src))
    tokens = list(tokenize.generate_tokens(io.StringIO(src).readline))
except (SyntaxError, tokenize.TokenError) as e:
    sys.exit("line %s: %s" % (getattr(e, "lineno", "?"), getattr(e, "msg", e)))

lines = src.split("\n")
inside = set()  # lines that begin, and those that end, in a string
open_end = set()
logical = {}  # the first line of each statement, and how deep it is
depth, new = 0, True
fstring = getattr(tokenize, "FSTRING_START", -1)
fstring_end = getattr(tokenize, "FSTRING_END", -1)
start = []
for t in tokens:
    if t.type == tokenize.INDENT:
        depth += 1
    elif t.type == tokenize.DEDENT:
        depth -= 1
    elif t.type in (tokenize.NL, tokenize.ENDMARKER):
        continue
    elif t.type == tokenize.NEWLINE:
        new = True
    elif t.type != tokenize.COMMENT and new:
        logical[t.start[0] - 1] = depth
        new = False
    if t.type == fstring:
        start.append(t.start[0])
    elif t.type == fstring_end or t.type == tokenize.STRING:
        first = start.pop() if t.type == fstring_end else t.start[0]
        inside.update(range(first, t.end[0]))
        open_end.update(range(first - 1, t.end[0] - 1))

out = []
for i, line in enumerate(lines):
    if i not in open_end:
        line = line.rstrip(" \t\r\f")
    if i in logical:
        line = "    " * logical[i] + line.lstrip(" \t\f")
    if i not in inside:
        if line == "" and i not in open_end and len(out) >= 2 and out[-2:] == ["", ""]:
            continue
        # Two blank lines around functions and classes.
        if logical.get(i) == 0 and line.startswith(("def ", "async def ", "class ", "@")) and out:
            at = len(out)
            while at and (out[at - 1].startswith("#") or out[at - 1].startswith("@")):
                at -= 1
            if at and not out[-1].startswith("@"):
                blanks = 0
                while blanks < at and out[at - 1 - blanks] == "":
                    blanks += 1
                if blanks < at:
                    out[at:at] = [""] * (2 - blanks)
    out.append(line)
result = "\n".join(out).rstrip() + "\n" if src.strip() else src
try:
    same = ast.dump(ast.parse(result)) == before
except SyntaxError:
    same = False
if not same:
    sys.exit("cannot format this file safely: install ruff or black")
sys.stdout.buffer.write(result.encode("utf-8"))
