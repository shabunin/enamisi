"""Extracts a function or a variable from Python code, and inlines a variable.

Reads {src, what, name, line, col, end_line, end_col} as JSON, with lines counted from 1 and columns
in UTF-8 bytes from 0. Writes {src: new source, title}, {kinds: what can be done} or {error}.
"""
import ast
import builtins
import json
import keyword
import re
import sys

FUNCTIONS = (ast.FunctionDef, ast.AsyncFunctionDef)
COMPREHENSIONS = (ast.ListComp, ast.SetComp, ast.DictComp, ast.GeneratorExp)
SCOPES = FUNCTIONS + (ast.Lambda, ast.ClassDef) + COMPREHENSIONS
LOOPS = (ast.For, ast.AsyncFor, ast.While)


def types(*names):
    """Some of these there are not in older versions of Python."""
    return tuple(getattr(ast, n) for n in names if hasattr(ast, n))


STRINGS = types("JoinedStr", "TemplateStr")


class Refused(Exception):
    pass


# --- The source ---

req = json.load(sys.stdin.buffer)
SRC = req["src"].encode()
LINES = SRC.split(b"\n")
STARTS = [0]
for ln in LINES:
    STARTS.append(STARTS[-1] + len(ln) + 1)
TREE = None


def read():
    global TREE
    try:
        TREE = ast.parse(SRC)
    except SyntaxError as err:
        raise Refused(f"the file has a syntax error in line {err.lineno}")
    for node in ast.walk(TREE):
        for child in ast.iter_child_nodes(node):
            child.parent = node
    TREE.parent = None


def at(line, col):
    return STARTS[line - 1] + col


def start(node):
    return at(node.lineno, node.col_offset)


def end(node):
    return at(node.end_lineno, node.end_col_offset)


def text(node):
    return SRC[start(node):end(node)].decode()


def first_line(stmt):
    """The line where a statement starts, with its decorators."""
    return min([stmt.lineno] + [d.lineno for d in getattr(stmt, "decorator_list", [])])


def indent(line):
    ln = LINES[line - 1]
    return ln[:len(ln) - len(ln.lstrip(b" \t"))].decode()


def ancestors(node):
    while node.parent is not None:
        node = node.parent
        yield node


def statement(node):
    while not isinstance(node, ast.stmt):
        node = node.parent
    return node


def block(stmt):
    """The statements that one is among."""
    for _, value in ast.iter_fields(stmt.parent):
        if isinstance(value, list) and any(v is stmt for v in value):
            return value


def index(stmts, stmt):
    return next(i for i, s in enumerate(stmts) if s is stmt)


def scopes(node):
    """The functions, lambdas, classes and comprehensions that a node is in, from the inside out."""
    for up in ancestors(node):
        if isinstance(up, SCOPES) and not any(start(p) <= start(node) and end(node) <= end(p) for p in outside(up)):
            yield up


def function_of(node):
    """The function that a node is in, or None. What is in the body of a class is in none that will do."""
    for up in scopes(node):
        if isinstance(up, FUNCTIONS):
            return up
        if isinstance(up, ast.ClassDef):
            raise Refused("this is in the body of a class, and not in a method")
    return None


# --- Names ---


def outside(node):
    """The parts of something with a scope of its own that are not in that scope."""
    if isinstance(node, ast.ClassDef):
        return node.decorator_list + node.bases + node.keywords
    if isinstance(node, COMPREHENSIONS):
        return [node.generators[0].iter]
    args = node.args
    out = [d for d in args.defaults + args.kw_defaults if d]
    out += [a.annotation for a in ast.walk(args) if isinstance(a, ast.arg) and a.annotation]
    if isinstance(node, FUNCTIONS):
        out += node.decorator_list + ([node.returns] if node.returns else [])
    return out


def swallows(stmt):
    """Whether a `with` may swallow an error, so that what is after it in it is left out."""
    return any(re.search(r"suppress|rais|ignor|catch|warn|exit|err|except", text(item.context_expr), re.I) for item in stmt.items)


def own(nodes):
    """What is in nodes, but not what is in scopes inside them."""
    stack = list(nodes)[::-1]
    while stack:
        node = stack.pop()
        yield node
        stack += (outside(node) if isinstance(node, SCOPES) else list(ast.iter_child_nodes(node)))[::-1]


def bindings(nodes):
    """Where names get a value: the names, with the nodes."""
    for node in own(nodes):
        if isinstance(node, ast.Name) and not isinstance(node.ctx, ast.Load):
            yield node.id, node
        elif isinstance(node, FUNCTIONS + (ast.ClassDef,)):
            yield node.name, node
        elif isinstance(node, (ast.Import, ast.ImportFrom)):
            for a in node.names:
                yield a.asname or a.name.split(".")[0], node
        elif isinstance(node, types("ExceptHandler", "MatchAs", "MatchStar")) and node.name:
            yield node.name, node
        elif isinstance(node, types("MatchMapping")) and node.rest:
            yield node.rest, node
        elif isinstance(node, COMPREHENSIONS):
            for sub in ast.walk(node):
                if isinstance(sub, ast.NamedExpr):
                    yield sub.target.id, sub


def bound(nodes):
    """The names that get a value, in order."""
    return list(dict.fromkeys(name for name, _ in bindings(nodes)))


def arguments(node):
    return [a.arg for a in ast.walk(node.args) if isinstance(a, ast.arg)]


def declared(nodes):
    """The names declared global or nonlocal."""
    return {n for node in own(nodes) if isinstance(node, (ast.Global, ast.Nonlocal)) for n in node.names}


def body_of(node):
    """What is in the scope of something that has one."""
    if isinstance(node, ast.Lambda):
        return [node.body]
    if isinstance(node, COMPREHENSIONS):
        parts = [node.key, node.value] if isinstance(node, ast.DictComp) else [node.elt]
        for i, g in enumerate(node.generators):
            parts += [g.target] + g.ifs + ([g.iter] if i else [])
        return parts
    return node.body


def free(node):
    """The names that something with a scope of its own takes from around it."""
    inner = body_of(node)
    # The body of a class is run at once, and what it reads before it binds is from around it.
    known = set() if isinstance(node, ast.ClassDef) else set(bound(inner)) - declared(inner)
    if isinstance(node, FUNCTIONS + (ast.Lambda,)):
        known |= set(arguments(node))
    used = set()
    for sub in own(inner):
        if isinstance(sub, ast.Name) and isinstance(sub.ctx, ast.Load):
            used.add(sub.id)
        elif isinstance(sub, SCOPES):
            used |= free(sub)
    return (used | declared(inner)) - known


def local_names(function):
    """The local variables of a function; of the module, its variables."""
    if function is None:
        return set(bound(TREE.body))
    return (set(arguments(function)) | set(bound(function.body))) - declared(function.body)


class Flow:
    """Follows code to see which variables are read that may not have got their value in it.

    have is the names that surely have a value, or None where one never gets to.
    """

    def __init__(self, names, mark=None, careful=False):
        self.names, self.mark = names, mark
        self.careful = careful  # about what a `with` may leave undone, by swallowing an error
        self.reads = []
        self.marked = None  # what had a value at the statement mark

    def read(self, name, have):
        if have is not None and name in self.names and name not in have and name not in self.reads:
            self.reads.append(name)

    def branch(self, work, part, have):
        """Follows what may or may not be run."""
        return work(part, have)

    def exprs(self, nodes, have):
        for node in nodes:
            have = self.expr(node, have)
        return have

    def expr(self, node, have):
        if node is None:
            return have
        if isinstance(node, ast.Name):
            if isinstance(node.ctx, ast.Load):
                self.read(node.id, have)
            return have
        if isinstance(node, SCOPES):
            have = self.exprs(outside(node), have)
            for name in sorted(free(node)):
                self.branch(self.read, name, have)
            return have
        if isinstance(node, ast.NamedExpr):
            return plus(self.expr(node.value, have), [node.target.id])
        if isinstance(node, (ast.BoolOp, ast.IfExp)):
            parts = node.values if isinstance(node, ast.BoolOp) else [node.test, node.body, node.orelse]
            have = self.expr(parts[0], have)
            self.branch(self.exprs, parts[1:], have)
            return have
        return self.exprs(ast.iter_child_nodes(node), have)

    def block(self, stmts, have):
        for s in stmts:
            have = self.stmt(s, have)
        return have

    def stmt(self, s, have):
        if s is self.mark:
            self.marked = have
        if isinstance(s, (ast.Return, ast.Raise)):
            self.exprs(ast.iter_child_nodes(s), have)
            return None
        if isinstance(s, (ast.Break, ast.Continue)):
            return None
        if isinstance(s, FUNCTIONS + (ast.ClassDef,)):
            return plus(self.expr(s, have), [s.name])
        if isinstance(s, ast.If):
            have = self.expr(s.test, have)
            return join(self.branch(self.block, s.body, have), self.branch(self.block, s.orelse, have))
        if isinstance(s, (ast.For, ast.AsyncFor)):
            have = self.expr(s.iter, have)
            self.branch(self.expr, s.target, have)
            self.branch(self.block, s.body, plus(have, bound([s.target])))
            self.branch(self.block, s.orelse, have)
            return have
        if isinstance(s, ast.While):
            have = self.expr(s.test, have)
            endless = isinstance(s.test, ast.Constant) and s.test.value
            self.branch(self.block, s.body, have)
            self.branch(self.block, s.orelse, have)
            return None if endless and not any(isinstance(n, ast.Break) for n in own(s.body)) else have
        if isinstance(s, types("Try", "TryStar")):
            ways = [self.branch(self.block, s.orelse, self.block(s.body, have))]
            for h in s.handlers:
                self.branch(self.expr, h.type, have)
                way = self.branch(self.block, h.body, plus(have, [h.name] if h.name else []))
                ways.append(way if way is None or not h.name else way - {h.name})
            last = self.block(s.finalbody, have)
            out = join(*ways)
            return None if out is None or last is None else out | last
        if isinstance(s, (ast.With, ast.AsyncWith)):
            for item in s.items:
                have = self.expr(item.context_expr, have)
                if item.optional_vars:
                    have = plus(self.expr(item.optional_vars, have), bound([item.optional_vars]))
            done = self.block(s.body, have)
            return join(done, have) if self.careful and swallows(s) else done
        if isinstance(s, types("Match")):
            have = self.expr(s.subject, have)
            ways, always = [], False
            for c in s.cases:
                way = self.branch(self.expr, c.guard, plus(have, bound([c.pattern])))
                ways.append(self.branch(self.block, c.body, way))
                always = always or not c.guard and isinstance(c.pattern, ast.MatchAs) and c.pattern.pattern is None
            return join(*ways, *([] if always else [have]))
        if isinstance(s, ast.AugAssign):
            if isinstance(s.target, ast.Name):
                self.read(s.target.id, have)
            return plus(self.expr(s.value, self.expr(s.target, have)), bound([s.target]))
        if isinstance(s, ast.Assign):
            return plus(self.exprs(s.targets, self.expr(s.value, have)), bound(s.targets))
        if isinstance(s, ast.AnnAssign):
            have = self.expr(s.target, self.expr(s.value, self.expr(s.annotation, have)))
            return plus(have, bound([s.target])) if s.value else have
        if isinstance(s, ast.Delete):
            have = self.exprs(s.targets, have)
            for name in bound(s.targets):
                self.read(name, have)
            return have if have is None else have - set(bound(s.targets))
        return plus(self.exprs(ast.iter_child_nodes(s), have), bound([s]))


def plus(have, names):
    return have if have is None else have | set(names)


def join(*ways):
    ways = [w for w in ways if w is not None]
    return set.intersection(*ways) if ways else None


# --- What is selected ---


def selection():
    a, b = at(req["line"], req["col"]), at(req["end_line"], req["end_col"])
    b = min(b, len(SRC))
    while a < b and SRC[a:a + 1].isspace():
        a += 1
    while a < b and SRC[b - 1:b].isspace():
        b -= 1
    if a == b:
        raise Refused("nothing is selected")
    return a, b


def selected_expr():
    """The expression that is selected, or None."""
    a, b = selection()
    while True:
        for node in ast.walk(TREE):
            if isinstance(node, ast.expr) and (start(node), end(node)) == (a, b):
                break
        else:
            # What a call is given alone may be without parentheses of its own.
            for node in ast.walk(TREE):
                if isinstance(node, ast.GeneratorExp) and (start(node), end(node)) == (a - 1, b + 1):
                    break
            else:
                node = None
            if node is not None:
                break
            if SRC[a:a + 1] + SRC[b - 1:b] != b"()":
                return None
            a, b = a + 1, b - 1
            while SRC[a:a + 1].isspace():
                a += 1
            while SRC[b - 1:b].isspace():
                b -= 1
            if a >= b:
                return None
            continue
        break
    ups = list(ancestors(node))
    if docstring(node):
        raise Refused("this is the documentation")
    if self_documenting(node):
        raise Refused("it is in a formatted string, which shows it as it is written")
    if isinstance(getattr(node, "ctx", ast.Load()), ast.Load) and not isinstance(node, (ast.Starred, ast.Slice)):
        if not any(isinstance(up, types("pattern")) for up in ups) and \
                not (isinstance(node, types("Constant", "FormattedValue", "Interpolation")) and isinstance(node.parent, STRINGS)):
            return node
    raise Refused("this cannot be taken out: select an expression that has a value")


def selected_stmts():
    """The statements that are selected, which are whole lines, and the line where the selection starts."""
    a, b = selection()
    best = None
    for node in ast.walk(TREE):
        for _, value in ast.iter_fields(node):
            if isinstance(value, list) and value and isinstance(value[0], ast.stmt):
                inside = [s for s in value if a <= at(first_line(s), len(indent(first_line(s)))) and end(s) <= b]
                if inside:
                    best = inside
                    break
        if best:
            break
    bad = Refused("select an expression, or whole statements")
    if not best:
        raise bad
    first, last = best[0], best[-1]
    line = SRC[:a].count(b"\n") + 1
    # Around them there may only be comments.
    for part in SRC[a:STARTS[first_line(first) - 1]].split(b"\n") + SRC[end(last):max(b, end(last))].split(b"\n"):
        if part.strip() and not part.strip().startswith(b"#"):
            raise bad
    before = SRC[STARTS[first.lineno - 1]:start(first)]
    rest = LINES[last.end_lineno - 1][last.end_col_offset:].strip()
    if before.strip() and not getattr(first, "decorator_list", None) or rest and not rest.startswith(b"#"):
        raise Refused("these statements are on a line with others")
    if SRC[start(first):].startswith(b"elif"):
        raise Refused("an `elif` cannot be taken out without its `if`")
    if any(docstring(s) for s in best):
        raise Refused("this is the documentation")
    if isinstance(first.parent, ast.Module) and any(isinstance(s, FUNCTIONS + (ast.ClassDef,)) for s in best):
        raise Refused("functions and classes of the module stay where they are")
    return best, min(line, first_line(first))


def self_documenting(node):
    """Whether something is in a formatted string like f"{x=}"."""
    for up in ancestors(node):
        if isinstance(up, types("FormattedValue", "Interpolation")):
            rest = SRC[end(up.value):].lstrip()
            return rest.startswith(b"=") and not rest.startswith(b"==")
    return False


def docstring(node):
    """Whether something is the documentation of a module, class or function."""
    stmt = node if isinstance(node, ast.stmt) else node.parent
    owner = stmt.parent
    return isinstance(stmt, ast.Expr) and isinstance(stmt.value, ast.Constant) and isinstance(stmt.value.value, str) \
        and isinstance(owner, FUNCTIONS + (ast.ClassDef, ast.Module)) and owner.body[0] is stmt


def check_name(name, function=None):
    if not name.isidentifier() or keyword.iskeyword(name):
        raise Refused(f"{name!r} is not a valid Python name")
    for node in ast.walk(function or TREE):
        same = (getattr(node, "id", None), getattr(node, "name", None), getattr(node, "arg", None),
                getattr(node, "asname", None), function is None and getattr(node, "attr", None))
        if name in same:
            raise Refused(f"there is a {name!r} already")


# --- Changing the source ---


def replaced(edits):
    """The source with places replaced: (start, end, text)."""
    out = SRC
    for a, b, new in sorted(edits, reverse=True):
        out = out[:a] + new.encode() + out[b:]
    new = out.decode()
    try:
        compile(new, "new", "exec", dont_inherit=True)
    except (SyntaxError, ValueError) as err:
        raise Refused(f"this would not be Python any more: {err}")
    return new


def instead(node, new):
    """The edit that puts something in place of an expression."""
    a, b = start(node), end(node)
    call = node.parent
    if isinstance(node, ast.GeneratorExp) and isinstance(call, ast.Call) and len(call.args) + len(call.keywords) == 1:
        if end(node) == end(call):
            new = "(" + new + ")"  # those of the call are counted as its own
    letters = lambda byte: byte.isalnum() or byte == b"_"
    word = lambda char: char.isalnum() or char == "_"
    return a, b, " " * (letters(SRC[a - 1:a]) and word(new[0])) + new + " " * (letters(SRC[b:b + 1]) and word(new[-1]))


def value_text(node):
    """An expression as it can stand after = or return."""
    src = text(node)
    lines = "\n" in src and not isinstance(node, (ast.List, ast.Dict, ast.Set) + COMPREHENSIONS)
    if isinstance(node, ast.Call):
        lines = "\n" in text(node.func)
    return "(" + src + ")" if lines or isinstance(node, ast.NamedExpr) else src


def insert_line(stmt):
    """The line to insert something before a statement: above its decorators and comments."""
    line = first_line(stmt)
    margin = indent(line)
    while line > 1 and LINES[line - 2].startswith(margin.encode() + b"#"):
        line -= 1
    return line


# --- A variable ---


def extract_variable(name):
    node = selected_expr()
    if node is None:
        raise Refused("select an expression")
    stmt = statement(node)
    scope = next((up for up in scopes(node) if isinstance(up, FUNCTIONS)), None)
    check_name(name, scope)
    check_order(node, stmt)
    child = node
    for up in ancestors(node):
        if child is stmt:
            break
        if isinstance(up, COMPREHENSIONS) and child is not up.generators[0] or isinstance(up, ast.Lambda) and child is up.body:
            raise Refused("it has a new value each time, inside " + ("a lambda" if isinstance(up, ast.Lambda) else "a comprehension"))
        if isinstance(up, ast.comprehension):
            if child is not up.iter or up.parent.generators[0] is not up:
                raise Refused("it has a new value each time, inside a comprehension")
        if isinstance(up, ast.While):
            raise Refused("it has a new value each time, as the condition of a loop")
        if isinstance(up, ast.IfExp) and child is not up.test or isinstance(up, ast.BoolOp) and child is not up.values[0] \
                or isinstance(up, ast.Compare) and any(child is c for c in up.comparators[1:]) \
                or isinstance(up, ast.Assert) and child is up.msg:
            raise Refused("it is evaluated only in some cases")
        if isinstance(up, types("match_case")) or isinstance(up, ast.withitem) and stmt.items[0] is not up:
            raise Refused("it can only be evaluated here")
        child = up
    line = first_line(stmt)
    if LINES[line - 1][:at(stmt.lineno, stmt.col_offset) - STARTS[line - 1]].strip() and line == stmt.lineno:
        raise Refused("this statement is on a line with others")
    if SRC[start(stmt):].startswith(b"elif"):
        raise Refused("it is only evaluated if the condition before is not met")
    title = f"Extracted the variable {name}"
    if isinstance(node.parent, ast.Expr):
        return replaced([(start(node), start(node), name + " = ")]), title
    new = f"{indent(line)}{name} = {value_text(node)}\n"
    return replaced([(STARTS[line - 1], STARTS[line - 1], new), instead(node, name)]), title


def acts(node):
    """Whether evaluating something may change what is, or what it is depends on what is."""
    return any(isinstance(n, CALLS) for n in ast.walk(node)), any(
        isinstance(n, (ast.Attribute, ast.Subscript)) or isinstance(n, ast.Name) and n.id not in LOCALS for n in ast.walk(node))


def check_order(node, stmt):
    """Refuses to evaluate something before what is evaluated before it now."""
    a = start(node)
    called, reads = acts(node)
    ups = list(ancestors(node))
    for up in ups:
        if up is stmt:
            break
        for part in ast.iter_child_nodes(up):
            if not hasattr(part, "lineno") or end(part) > a or any(part is u for u in ups):
                continue
            if isinstance(up, ast.Call) and part is up.func:
                continue  # what is called is looked up before; it is not changed by what it is given
            other_calls, other_reads = acts(part)
            if called and (other_calls or other_reads) or reads and other_calls:
                raise Refused(f"it would be evaluated before `{' '.join(text(part).split())[:30]}`, which comes first now")


# --- A function ---


def waits(nodes):
    """Whether something is awaited."""
    for node in own(nodes):
        if isinstance(node, (ast.Await, ast.AsyncFor, ast.AsyncWith)):
            return True
        if isinstance(node, COMPREHENSIONS) and any(
                isinstance(s, ast.Await) or isinstance(s, ast.comprehension) and s.is_async for s in ast.walk(node)):
            return True
    return False


def names_after(stmts, function, names):
    """The variables that may be read after statements, and those that may be read after an error in them."""
    flow, errors = Flow(names, careful=True), Flow(names, careful=True)
    last, have, caught = stmts[-1], set(), False
    while True:
        stmts = block(last)
        rest = stmts[index(stmts, last) + 1:]
        have = flow.block(rest, have)
        if caught:
            errors.block(rest, set())
        up = last.parent
        if up is function or up is TREE:
            return flow.reads, errors.reads
        if isinstance(up, LOOPS):
            flow.stmt(up, set())  # once more
            have = set()
        elif isinstance(up, (ast.With, ast.AsyncWith)) and swallows(up):
            have, caught = set(), True  # what is after may be left out
        elif isinstance(up, ast.ExceptHandler):
            up = up.parent
            flow.block(up.finalbody, set())
            have = set()
        elif hasattr(up, "handlers"):
            if stmts is up.body:
                for h in up.handlers:
                    errors.block(h.body, set())
                caught = caught or bool(up.handlers)
                have = flow.block(up.orelse, have)
            errors.block(up.finalbody, set())
            if stmts is not up.finalbody:
                have = flow.block(up.finalbody, have)
        elif isinstance(up, types("match_case")):
            up = up.parent
        last = up


def check_statements(stmts):
    inside = list(own(stmts))
    for node in inside:
        if isinstance(node, (ast.Yield, ast.YieldFrom)):
            raise Refused("there is a `yield` in it")
        if isinstance(node, (ast.Global, ast.Nonlocal)):
            raise Refused("there is a `global` or `nonlocal` in it")
        if isinstance(node, ast.ImportFrom) and node.names[0].name == "*":
            raise Refused("there is an `import *` in it")
        if isinstance(node, (ast.Break, ast.Continue)):
            loop = next(up for up in ancestors(node) if isinstance(up, LOOPS))
            if not any(n is loop for n in inside):
                raise Refused(f"there is a `{type(node).__name__.lower()}` of a loop in it that is not selected")


def check_closures(function, stmts, changed, inputs, names):
    """Refuses what functions inside the function would not see any more, or would change unseen."""
    a, b = start(stmts[0]), end(stmts[-1])
    inner = lambda n: isinstance(n, FUNCTIONS + (ast.Lambda, ast.ClassDef))
    for node in own(function.body):
        for sub in [node] if inner(node) else ast.walk(node) if isinstance(node, COMPREHENSIONS) else []:
            if not inner(sub):
                continue
            used = free(sub) & names
            if a <= start(sub) < b:
                if declared([sub]) & names or any(isinstance(n, ast.Nonlocal) for n in ast.walk(sub)):
                    raise Refused("a function in it changes variables of the function around it")
                loop = next((up for up in ancestors(stmts[0]) if isinstance(up, LOOPS)), None)
                for name, where in bindings(function.body):
                    s = start(where)
                    if name in used and (s >= b or loop is not None and start(loop) <= s < a):
                        raise Refused(f"`{name}`, which is used by a function in it, changes later")
            elif used & changed:
                raise Refused(f"`{min(used & changed)}` is also used by a function inside this one")
            elif {n for x in ast.walk(sub) if isinstance(x, ast.Nonlocal) for n in x.names} & (changed | inputs):
                raise Refused("a function inside this one changes what it uses")


def extract_function(name):
    check_name(name)
    node = selected_expr()
    if node is not None and not isinstance(node.parent, ast.Expr):
        stmts, line = None, None
        what = [node]
        function = function_of(node)
        if any(isinstance(n, (ast.Yield, ast.YieldFrom, ast.NamedExpr)) for n in own(what)):
            raise Refused("there is a `yield` or `:=` in it")
        if isinstance(node, ast.Name) and node.id == "super":
            raise Refused("`super` only works where it is")
    else:
        stmts, line = selected_stmts()
        what = stmts
        function = function_of(stmts[0])
        check_statements(stmts)

    names = local_names(function)
    inputs, outputs, returns = [], [], False
    if stmts is None:
        around = set()  # what comprehensions and lambdas around it define
        for up in ancestors(node):
            if isinstance(up, ast.stmt):
                break
            if isinstance(up, ast.Lambda):
                around |= set(arguments(up))
            elif isinstance(up, COMPREHENSIONS):
                around |= set(bound([g.target for g in up.generators]))
        names = around | (names if function else set())
        flow = Flow(names)
        flow.expr(node, set())
        inputs = flow.reads
    else:
        changed = [n for n in bound(stmts) if n in names]
        if function and set(bound(stmts)) & declared(function.body):
            raise Refused("it changes a variable that is declared global or nonlocal")
        flow = Flow(names, careful=True)
        flow.block(stmts, set())
        done = Flow(names).block(stmts, set())
        inputs = flow.reads if function else [n for n in flow.reads if n in changed]
        if not function:
            used = {n for sub in ast.walk(TREE) if isinstance(sub, SCOPES) for n in free(sub)}
            if used & set(changed):
                raise Refused(f"`{min(used & set(changed))}` is used by functions of the module, which may be called meanwhile")
        start_flow = Flow(names, stmts[0])
        start_flow.block(function.body if function else TREE.body, set(arguments(function)) if function else set())
        had = start_flow.marked if start_flow.marked is not None else names
        for n in inputs:
            if n not in had:
                raise Refused(f"`{n}` may have no value yet where the selection starts")
        if any(isinstance(n, ast.Return) for n in own(stmts)):
            if done is not None:
                raise Refused("it returns in some cases, and in others not")
            returns = True
        elif done is not None:
            after, errors = names_after(stmts, function, names)
            for n in changed:
                if n in errors:
                    raise Refused(f"`{n}` is also used where errors are handled")
            # What is bound in a module is what it is to those who import it.
            outputs = [n for n in changed if n in after or not function]
            for node in own(stmts):
                if isinstance(node, ast.Name) and isinstance(node.ctx, ast.Del) and node.id in outputs:
                    raise Refused(f"`{node.id}` is deleted in it, and used after")
            guarded = any(isinstance(n, (ast.With, ast.AsyncWith)) for n in own(stmts))
            for n in outputs:
                if n not in inputs and (n not in done or guarded and n in had):
                    if n not in had:
                        raise Refused(f"`{n}` may have got no value where the selection ends")
                    inputs = inputs + [n]
        if function:
            check_closures(function, stmts, set(changed), set(inputs), names)

    # Where it goes, and how it is called.
    decorator, call = "", name
    if function is None:
        place = statement(node or stmts[0])
        while place.parent is not TREE:
            place = place.parent
    else:
        place = function
        scope = next(up for up in ancestors(function) if isinstance(up, FUNCTIONS + (ast.ClassDef, ast.Module)))
        special = isinstance(scope, ast.ClassDef)
        marks = {d.id for d in function.decorator_list if isinstance(d, ast.Name)}
        positional = function.args.posonlyargs + function.args.args
        if special and "staticmethod" not in marks and function.name != "__new__":
            first = positional[0].arg if positional else ""
            if first not in ("self", "cls", "mcs", "mcls", "metacls", "klass"):
                raise Refused(f"`{function.name}` is in a class, but does not look like a method")
            if stmts is not None and first in changed:
                raise Refused(f"`{first}` is changed in it")
            inputs = [first] + [n for n in inputs if n != first]
            call = first + "." + name
            if "classmethod" in marks or function.name in ("__init_subclass__", "__class_getitem__"):
                decorator = "@classmethod"
        else:
            for n in own(what):
                if isinstance(n, ast.Name) and n.id in ("super", "__class__"):
                    raise Refused("there is a `super` in it")
            if special:
                decorator = "@staticmethod"
                call = scope.name + "." + name
    asynchronous = waits(what)
    margin = indent(first_line(place))
    unit = "    "
    if function and function.body[0].lineno > function.lineno:
        unit = indent(function.body[0].lineno)[len(margin):] or unit
    inner = margin + unit

    hints = {}
    if function:
        again = bound(function.body)
        for a in ast.walk(function.args):
            if isinstance(a, ast.arg) and a.annotation and a.arg not in again and a not in (function.args.vararg, function.args.kwarg):
                hints[a.arg] = ": " + " ".join(text(a.annotation).split())
    params = ", ".join(n + hints.get(n, "") for n in inputs)
    given = ", ".join(inputs[1:] if call.startswith(tuple(n + "." for n in inputs[:1])) else inputs)
    call = f"{'await ' if asynchronous else ''}{call}({given})"
    code = [margin + decorator] if decorator else []
    code.append(f"{margin}{'async ' if asynchronous else ''}def {name}({params}):")

    edits = []
    if stmts is None:
        code.append(f"{inner}return {value_text(node)}")
        up = node.parent
        if asynchronous and (isinstance(up, (ast.Attribute, ast.Subscript, ast.Await)) and up.value is node or
                             isinstance(up, ast.Call) and up.func is node or
                             isinstance(up, ast.BinOp) and isinstance(up.op, ast.Pow)):
            call = "(" + call + ")"
        edits.append(instead(node, call))
    else:
        old = indent(first_line(stmts[0]))
        strings = set()  # the lines that a string goes on in, which are not to be indented
        for s in stmts:
            for n in ast.walk(s):
                if isinstance(n, STRINGS) or isinstance(n, ast.Constant) and isinstance(n.value, (str, bytes)):
                    strings |= set(range(n.lineno + 1, n.end_lineno + 1))
        final = stmts[-1].end_lineno
        a, b = selection()
        final = max(final, SRC[:b].count(b"\n") + 1)
        for number in range(line, final + 1):
            ln = LINES[number - 1].decode()
            if number in strings or not ln.strip():
                code.append(ln if number in strings else "")
            else:
                code.append(inner + (ln[len(old):] if ln.startswith(old) else ln.lstrip()))
        if outputs:
            code.append(f"{inner}return {', '.join(outputs)}")
            call = ", ".join(outputs) + " = " + call
        elif returns:
            call = "return " + call
        edits.append((STARTS[line - 1], STARTS[final - 1] + len(LINES[final - 1]), old + call))
    where = insert_line(place)
    if function is None and stmts is not None:
        where = min(where, line)
    gap = "\n\n" if not margin else "\n"
    lead = gap if where > 1 and LINES[where - 2].strip() and function is None else ""
    edits.append((STARTS[where - 1], STARTS[where - 1], lead + "\n".join(code) + "\n" + gap))
    if stmts is not None and where == line:
        a, b, call = edits.pop(0)
        return replaced([(a, b, edits[0][2] + call)]), f"Extracted the function {name}"
    return replaced(edits), f"Extracted the function {name}"


# --- Putting the value of a variable in its place ---

PLAIN = (ast.Name, ast.Constant, ast.operator, ast.unaryop, ast.boolop, ast.cmpop, ast.BinOp, ast.UnaryOp,
         ast.BoolOp, ast.Compare, ast.IfExp, ast.Tuple, ast.expr_context)
ATOMS = (ast.Name, ast.Constant, ast.Attribute, ast.Call, ast.Subscript, ast.List, ast.Dict, ast.Set, ast.ListComp,
         ast.SetComp, ast.DictComp) + STRINGS
NEW = (ast.List, ast.Dict, ast.Set, ast.Lambda) + COMPREHENSIONS
SAME = (ast.Name, ast.Attribute, ast.Subscript, ast.Constant)
CALLS = (ast.Call, ast.Await, ast.Yield, ast.YieldFrom, ast.NamedExpr)


def inline():
    cursor = at(req["line"], req["col"])
    target = None
    for node in ast.walk(TREE):
        if isinstance(node, ast.Name) and start(node) <= cursor <= end(node):
            target = node
    if target is None:
        raise Refused("there is no variable here")
    name = target.id
    function = function_of(target)
    if function is None or name not in local_names(function) or name in arguments(function):
        raise Refused(f"`{name}` is not a local variable")
    for up in ancestors(target):
        if isinstance(up, ast.Lambda) and name in arguments(up) or \
                isinstance(up, COMPREHENSIONS) and name in bound([g.target for g in up.generators]):
            raise Refused(f"`{name}` is not a local variable")
    places = [node for n, node in bindings(function.body) if n == name]
    if len(places) != 1:
        raise Refused(f"`{name}` gets a value in {len(places)} places")
    assign = places[0].parent
    if not (isinstance(assign, ast.Assign) and len(assign.targets) == 1 and assign.targets[0] is places[0]) and \
            not (isinstance(assign, ast.AnnAssign) and assign.value):
        raise Refused(f"`{name}` is not just given a value")
    value = assign.value

    uses = []
    stmts = block(assign)
    later = stmts[index(stmts, assign) + 1:]
    for node in ast.walk(function):
        if not isinstance(node, ast.Name) or node.id != name or node is places[0]:
            continue
        ups = list(ancestors(node))
        ups = ups[:index(ups, function)]
        if any(isinstance(up, COMPREHENSIONS) and name in bound([g.target for g in up.generators]) for up in ups):
            continue  # another one
        if any(isinstance(up, FUNCTIONS + (ast.Lambda, ast.ClassDef)) for up in ups):
            raise Refused(f"`{name}` is used by a function inside this one")
        if not any(up is s for up in ups for s in later):
            raise Refused(f"`{name}` is also used where it may have another value")
        for up in ups:
            if isinstance(up, COMPREHENSIONS) and set(bound([g.target for g in up.generators])) & {
                    n.id for n in ast.walk(value) if isinstance(n, ast.Name)}:
                raise Refused("names in it mean something else in a comprehension")
            if isinstance(up, STRINGS) and (sys.version_info < (3, 12) or self_documenting(node)):
                raise Refused(f"`{name}` is used in a formatted string")
        repeated = [up for up in ups if isinstance(up, LOOPS + COMPREHENSIONS) and start(up) > start(assign)]
        uses.append((node, repeated[-1] if repeated else None))
    if not uses:
        raise Refused(f"`{name}` is not used")

    reads = {n.id for n in ast.walk(value) if isinstance(n, ast.Name)}
    if any(isinstance(n, CALLS) for n in ast.walk(value)) and (len(uses) > 1 or uses[0][1]):
        raise Refused("what it calls would be called more than once")
    if len(uses) > 1 or uses[0][1]:
        for use, _ in uses:
            up = use.parent
            changed = isinstance(up, (ast.Attribute, ast.Subscript)) and (
                not isinstance(up.ctx, ast.Load) or isinstance(up.parent, ast.Call) and up.parent.func is up)
            if isinstance(value, NEW) or changed and not isinstance(value, SAME):
                raise Refused("there would be several of it, and not one")
    known = local_names(function) | set(dir(builtins))
    plain = reads <= known and all(isinstance(n, PLAIN) for n in ast.walk(value)) and \
        not any(isinstance(n, ast.Nonlocal) for n in ast.walk(function))
    for use, loop in uses:
        first, last = end(assign), start(use)
        for s in later:
            for n in ast.walk(s):
                if not hasattr(n, "lineno"):
                    continue
                before = first <= start(n) and end(n) <= last or loop is not None and start(loop) <= start(n) < end(loop)
                if not before:
                    continue
                if isinstance(n, ast.Name) and n.id in reads and not isinstance(n.ctx, ast.Load):
                    raise Refused(f"`{n.id}`, which its value depends on, changes before it is used")
                stored = isinstance(n, (ast.Attribute, ast.Subscript)) and not isinstance(n.ctx, ast.Load)
                if not plain and (stored or isinstance(n, CALLS)):
                    raise Refused("what happens before it is used may change its value")
    for n, node in bindings(function.body):
        if n in reads and not isinstance(node, ast.Name) and start(node) > end(assign):
            raise Refused(f"`{n}`, which its value depends on, changes before it is used")

    edits = []
    for use, _ in uses:
        src, up = value_text(value), use.parent
        alone = isinstance(up, (ast.Assign, ast.AnnAssign, ast.AugAssign, ast.Return, ast.Expr, ast.keyword)) or \
            isinstance(up, ast.Call) and up.func is not use
        bare = isinstance(value, ATOMS) or alone and not isinstance(value, (ast.Tuple, ast.GeneratorExp) + CALLS)
        number = isinstance(value, ast.Constant) and not isinstance(value.value, (str, bytes))
        wrapped = src != text(value) or isinstance(value, ast.GeneratorExp)
        if not wrapped and (not bare or number and isinstance(up, ast.Attribute)):
            src = "(" + src + ")"
        edits.append(instead(use, src))
    line = assign.lineno
    if LINES[line - 1][:assign.col_offset].strip():
        raise Refused("this statement is on a line with others")
    rest = LINES[assign.end_lineno - 1][assign.end_col_offset:].strip()
    if rest and not rest.startswith(b"#"):
        raise Refused("this statement is on a line with others")
    edits.append((STARTS[line - 1], min(STARTS[assign.end_lineno], len(SRC)), ""))
    return replaced(edits), f"Inlined {name}"


# --- What is asked for ---


def run(what, name):
    global LOCALS
    read()
    LOCALS = set()
    for node in ast.walk(TREE):
        if isinstance(node, FUNCTIONS + (ast.Lambda,)):
            LOCALS |= set(arguments(node)) | set(bound(body_of(node)))
    if what == "inline":
        return inline()
    return (extract_function if what == "extract-function" else extract_variable)(name)


def main():
    if req["what"] != "applicable":
        src, title = run(req["what"], req.get("name", ""))
        return {"src": src, "title": title}
    kinds = []
    empty = (req["line"], req["col"]) == (req["end_line"], req["end_col"])
    for what in ["inline"] if empty else ["extract-function", "extract-variable"]:
        try:
            run(what, "a_name_for_it")
            kinds.append(what)
        except Refused:
            pass
    return {"kinds": kinds}


try:
    answer = main()
except Refused as err:
    answer = {"error": str(err)}
print(json.dumps(answer))
