package analysis

import (
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// This file finds out what the names in a C file refer to, without preprocessing it: which are
// local to a block, and which are members, tags or labels.

type cSpace byte // a name space of C

const (
	cOrdinary cSpace = iota
	cTag
	cMember
	cLabel
)

type cToken struct {
	text string
	off  int
	word bool // an identifier or a keyword
}

type cScope struct {
	parent *cScope
	number int
	decls  [2]map[string]cDecl // ordinary names and tags
}

type cDecl struct {
	off    int
	static bool
	object bool // a variable or a function, not a type, constant or macro
}

type cUse struct {
	cToken
	space  cSpace
	scope  *cScope // where it stands; for a label, its function
	decl   bool
	owner  int  // of a member that is declared here: the number of its struct
	macros bool // stands in a preprocessor directive
}

// cFile is what is known about one C file.
type cFile struct {
	path     string
	src      string
	root     *cScope
	scopes   int
	owners   int
	uses     []cUse
	includes []string
	macros   map[string]bool
	types    map[string]bool // names of typedefs
}

// where returns the scope that a use refers to: where the name is declared, or the file's.
func (f *cFile) where(u cUse) *cScope {
	if u.space > cTag {
		return u.scope
	}
	for s := u.scope; s != f.root; s = s.parent {
		if d, ok := s.decls[u.space][u.text]; ok && d.off <= u.off {
			return s
		}
	}
	return f.root
}

func (f *cFile) newScope(parent *cScope) *cScope {
	f.scopes++
	return &cScope{parent: parent, number: f.scopes, decls: [2]map[string]cDecl{{}, {}}}
}

type cDirective struct {
	name string
	toks []cToken
}

var cPunct = []string{"...", "->", "++", "--", "<<=", ">>=", "<<", ">>", "<=", ">=", "==", "!=", "&&", "||", "+=", "-=", "*=", "/=", "%=", "&=", "|=", "^=", "##"}

// lexC splits C source into tokens. The tokens of each preprocessor line are one directive, whose
// place among the others is marked by a token with an empty text.
func lexC(src string) (toks []cToken, directives map[int]cDirective) {
	directives = make(map[int]cDirective)
	lineStart := true
	var dir *cDirective
	dirAt := 0
	endDirective := func() {
		if dir != nil {
			directives[dirAt] = *dir
			dir = nil
		}
	}
	emit := func(t cToken) {
		if dir == nil {
			toks = append(toks, t)
		} else if dir.name == "" {
			dir.name = t.text
		} else {
			dir.toks = append(dir.toks, t)
		}
	}
	for i := 0; i < len(src); {
		c := src[i]
		switch {
		case c == '\\' && strings.HasPrefix(src[i:], "\\\n"):
			i += 2
		case c == '\n':
			endDirective()
			lineStart = true
			i++
		case c == ' ' || c == '\t' || c == '\r' || c == '\f' || c == '\v':
			i++
		case strings.HasPrefix(src[i:], "//"):
			for i < len(src) && (src[i] != '\n' || src[i-1] == '\\') {
				i++
			}
		case strings.HasPrefix(src[i:], "/*"):
			if n := strings.Index(src[i+2:], "*/"); n >= 0 {
				i += n + 4
			} else {
				i = len(src)
			}
		case c == '#' && lineStart:
			lineStart = false
			dir, dirAt = &cDirective{}, i
			toks = append(toks, cToken{off: i})
			i++
		case c == '"' || c == '\'' || c == '<' && dir != nil && dir.name == "include" && len(dir.toks) == 0:
			end := c
			if c == '<' {
				end = '>'
			}
			j := i + 1
			for j < len(src) && src[j] != end && src[j] != '\n' {
				if src[j] == '\\' && c != '<' {
					j++
				}
				j++
			}
			j = min(j+1, len(src))
			if src[j-1] == '\n' {
				j--
			}
			emit(cToken{text: src[i:j], off: i})
			i, lineStart = j, false
		case isIdentByte(c) || c >= 0x80 || c == '$' || c == '.' && i+1 < len(src) && src[i+1] >= '0' && src[i+1] <= '9':
			j := i + 1
			number := c >= '0' && c <= '9' || c == '.'
			for j < len(src) && (isIdentByte(src[j]) || src[j] >= 0x80 || src[j] == '$' || number && (src[j] == '.' || src[j] == '\'' || (src[j] == '+' || src[j] == '-') && strings.ContainsRune("eEpP", rune(src[j-1])))) {
				j++
			}
			emit(cToken{text: src[i:j], off: i, word: !number})
			i, lineStart = j, false
		default:
			n := 1
			for _, p := range cPunct {
				if strings.HasPrefix(src[i:], p) {
					n = len(p)
					break
				}
			}
			emit(cToken{text: src[i : i+n], off: i})
			i, lineStart = i+n, false
		}
	}
	endDirective()
	return toks, directives
}

var (
	cStorage   = words("typedef extern static auto register inline _Noreturn _Thread_local thread_local __inline __inline__ __extension__ constexpr noreturn")
	cTypes     = words("void char short int long float double signed unsigned _Bool _Complex _Imaginary const volatile restrict _Atomic __restrict __restrict__ __const __volatile__ __signed__ __int128 __builtin_va_list _Float128 nullptr_t")
	cQualifier = words("const volatile restrict _Atomic __restrict __restrict__ __const __volatile__")
	cGrouping  = words("__attribute__ __declspec _Alignas alignas typeof __typeof__ typeof_unqual __asm__ asm __asm _BitInt")
	cControl   = words("if else for while do switch case default return break continue goto")
	cOther     = words("sizeof struct union enum _Generic _Alignof alignof _Static_assert static_assert true false nullptr defined __alignof__ bool")
)

func words(s string) map[string]bool {
	out := make(map[string]bool)
	for _, w := range strings.Fields(s) {
		out[w] = true
	}
	return out
}

func isCKeyword(w string) bool {
	return cStorage[w] || cTypes[w] || cGrouping[w] || cControl[w] || cOther[w]
}

var reCTypedef = regexp.MustCompile(`(?s)\btypedef\b[^;{]*?(?:\{.*?\}[^;{]*?)?\b([A-Za-z_]\w*)\s*(?:\[[^;]*)?;|\btypedef\b[^;{]*\(\s*\*\s*([A-Za-z_]\w*)\s*\)`)

// parseC finds the names in a C file. Types are names that other files define as types.
func parseC(filePath, src string, types map[string]bool) *cFile {
	f := &cFile{path: filePath, src: src, macros: make(map[string]bool), types: make(map[string]bool)}
	f.root = &cScope{decls: [2]map[string]cDecl{{}, {}}}
	toks, directives := lexC(src)

	// Of the branches of an #if only one is there at a time. Take the first one as part of the
	// file, and look at the others by themselves.
	type branch struct {
		toks  []cToken
		after int // the number of tokens before it
	}
	var main []cToken
	var others []branch
	var nest []int // for each #if: 0 in the first branch, or 1 more than the index of another one
	var open []bool
	at := func() *[]cToken {
		for i := len(nest) - 1; i >= 0; i-- {
			if nest[i] > 0 {
				return &others[nest[i]-1].toks
			}
		}
		return &main
	}
	other := func() {
		outer := main
		if k := len(nest) - 1; k >= 0 {
			nest[k] = 0
			if p := at(); p != &main {
				outer = nil
			}
			others = append(others, branch{after: len(outer)})
			nest[k] = len(others)
		}
	}
	for _, t := range toks {
		if t.text != "" {
			p := at()
			*p = append(*p, t)
			continue
		}
		d := directives[t.off]
		switch d.name {
		case "if", "ifdef", "ifndef":
			nest, open = append(nest, 0), append(open, false)
			if d.name == "if" && len(d.toks) == 1 && d.toks[0].text == "0" {
				other()
				open[len(open)-1] = true
			}
		case "else", "elif", "elifdef", "elifndef":
			if k := len(nest) - 1; k >= 0 {
				if open[k] { // after #if 0
					nest[k], open[k] = 0, false
				} else {
					other()
				}
			}
		case "endif":
			if len(nest) > 0 {
				nest, open = nest[:len(nest)-1], open[:len(open)-1]
			}
		}
		f.directive(d)
	}

	p := &cParser{f: f, toks: main, scope: f.root, types: types, at: make([]*cScope, len(main))}
	for p.more() {
		p.external()
	}
	for _, b := range others {
		scope := f.root
		if b.after > 0 && b.after <= len(p.at) && p.at[b.after-1] != nil {
			scope = p.at[b.after-1]
		}
		q := &cParser{f: f, toks: b.toks, scope: scope, types: types, at: make([]*cScope, len(b.toks))}
		if len(b.toks) > 0 && scope != f.root {
			q.function = scope
		}
		for q.more() {
			if scope == f.root {
				q.external()
			} else {
				q.statement()
			}
		}
	}
	slices.SortStableFunc(f.uses, func(a, b cUse) int { return a.off - b.off })
	return f
}

// directive notes the names in a preprocessor line.
func (f *cFile) directive(d cDirective) {
	scope := f.root
	toks := d.toks
	switch d.name {
	case "include", "include_next", "import":
		if len(toks) > 0 && strings.HasPrefix(toks[0].text, `"`) {
			f.includes = append(f.includes, strings.Trim(toks[0].text, `"`))
		}
		return
	case "pragma", "error", "warning", "line":
		return
	case "define":
		if len(toks) == 0 {
			return
		}
		name := toks[0]
		f.macros[name.text] = true
		f.declare(f.root, cOrdinary, name, cDecl{off: 0})
		f.uses = append(f.uses, cUse{cToken: name, scope: f.root, decl: true, macros: true})
		toks = toks[1:]
		if len(toks) > 0 && toks[0].text == "(" && toks[0].off == name.off+len(name.text) {
			scope = f.newScope(f.root)
			for len(toks) > 0 {
				t := toks[0]
				toks = toks[1:]
				if t.word {
					f.declare(scope, cOrdinary, t, cDecl{off: t.off})
					f.uses = append(f.uses, cUse{cToken: t, scope: scope, decl: true, macros: true})
				}
				if t.text == ")" {
					break
				}
			}
		}
	}
	for i, t := range toks {
		if !t.word || isCKeyword(t.text) {
			continue
		}
		u := cUse{cToken: t, scope: scope, macros: true}
		if i > 0 {
			switch toks[i-1].text {
			case ".", "->":
				u.space = cMember
			case "struct", "union", "enum":
				u.space = cTag
			}
		}
		f.uses = append(f.uses, u)
	}
}

func (f *cFile) declare(s *cScope, space cSpace, t cToken, d cDecl) {
	if old, ok := s.decls[space][t.text]; ok {
		old.static = old.static || d.static
		s.decls[space][t.text] = old
		return
	}
	s.decls[space][t.text] = d
}

type cParser struct {
	f        *cFile
	toks     []cToken
	i        int
	scope    *cScope
	function *cScope // of the function that is being parsed
	types    map[string]bool
	at       []*cScope // where each token stands
}

func (p *cParser) more() bool { return p.i < len(p.toks) }

func (p *cParser) peek(n int) string {
	if p.i+n < len(p.toks) {
		return p.toks[p.i+n].text
	}
	return ""
}

func (p *cParser) isName(n int) bool {
	return p.i+n < len(p.toks) && p.toks[p.i+n].word && !isCKeyword(p.toks[p.i+n].text)
}

func (p *cParser) next() cToken {
	t := p.toks[p.i]
	p.at[p.i] = p.scope
	p.i++
	return t
}

func (p *cParser) accept(text string) bool {
	if p.peek(0) == text {
		p.next()
		return true
	}
	return false
}

func (p *cParser) use(space cSpace, t cToken) {
	p.f.uses = append(p.f.uses, cUse{cToken: t, space: space, scope: p.scope})
}

// in parses something in a scope of its own.
func (p *cParser) in(s *cScope, parse func()) {
	before := p.scope
	p.scope = s
	parse()
	p.scope = before
	if p.i > 0 {
		p.at[p.i-1] = before
	}
}

func (p *cParser) external() {
	start := p.i
	switch {
	case p.peek(0) == "extern" && strings.HasPrefix(p.peek(1), `"`) && p.peek(2) == "{":
		p.next()
		p.next()
		p.next()
	case p.isName(0) && p.peek(1) == "(" && !p.types[p.peek(0)] && !p.f.types[p.peek(0)]:
		// A macro, which may stand for a declaration or for the head of a function.
		p.use(cOrdinary, p.next())
		p.group()
		if p.peek(0) == "{" {
			before := p.function
			p.function = p.f.newScope(p.scope)
			p.in(p.function, p.block)
			p.function = before
		}
		p.accept(";")
	default:
		p.declaration()
	}
	if p.i == start {
		p.next()
	}
}

// declStart reports whether a declaration begins here, and not an expression.
func (p *cParser) declStart() bool {
	w := p.peek(0)
	if cStorage[w] || cTypes[w] || w == "struct" || w == "union" || w == "enum" || w == "bool" || w == "typeof" || w == "__typeof__" || w == "__attribute__" || w == "_Alignas" || w == "alignas" {
		return true
	}
	if !p.isName(0) {
		return false
	}
	if p.isName(1) || cTypes[p.peek(1)] {
		return true
	}
	known := p.types[w] || p.f.types[w] || strings.HasSuffix(w, "_t")
	n := 1
	for p.peek(n) == "*" || p.peek(n) == "const" {
		n++
	}
	if n > 1 && p.isName(n) {
		after := p.peek(n + 1)
		return known || after == "=" || after == ";" || after == "," || after == "["
	}
	return known && p.peek(1) == "(" && p.peek(2) == "*"
}

// specifiers parses what a declaration begins with.
func (p *cParser) specifiers() (d cDecl, ok bool) {
	d.object = true
	typed := false
	for p.more() {
		w := p.peek(0)
		switch {
		case cStorage[w]:
			d.static = d.static || w == "static"
			if w == "typedef" {
				d.object = false
			}
			p.next()
		case cTypes[w] || w == "bool":
			typed = typed || !cQualifier[w]
			p.next()
		case cGrouping[w]:
			typed = typed || strings.Contains(w, "typeof") || w == "_BitInt"
			p.next()
			p.group()
		case w == "struct" || w == "union" || w == "enum":
			typed = true
			p.aggregate()
		case p.isName(0) && !typed:
			// A type, or a macro in front of it.
			if n := p.peek(1); n == "(" && !p.types[w] && !p.f.types[w] || n == ";" || n == "=" || n == "," {
				return d, ok
			}
			if !cTypes[p.peek(1)] && !cStorage[p.peek(1)] && p.peek(1) != "struct" && p.peek(1) != "union" && p.peek(1) != "enum" {
				typed = true
			}
			p.use(cOrdinary, p.next())
		case p.isName(0) && p.isName(1): // int MACRO f(void)
			p.use(cOrdinary, p.next())
		default:
			return d, ok
		}
		ok = true
	}
	return d, ok
}

// aggregate parses a struct, union or enum specifier.
func (p *cParser) aggregate() {
	isEnum := p.next().text == "enum"
	for cGrouping[p.peek(0)] {
		p.next()
		p.group()
	}
	if p.isName(0) {
		t := p.next()
		p.use(cTag, t)
		if p.peek(0) == "{" || p.peek(0) == ";" {
			p.f.uses[len(p.f.uses)-1].decl = true
			p.f.declare(p.scope, cTag, t, cDecl{off: t.off})
		}
	}
	if isEnum && p.accept(":") {
		p.specifiers()
	}
	if p.peek(0) != "{" {
		return
	}
	if isEnum {
		p.next()
		for p.more() && !p.accept("}") {
			if p.isName(0) {
				p.declared(p.next(), cDecl{})
			}
			p.expression(",", "}")
			p.accept(",")
		}
		return
	}
	p.f.owners++
	p.members(p.f.owners)
}

func (p *cParser) members(owner int) {
	p.next()
	for p.more() && !p.accept("}") {
		start := p.i
		if w := p.peek(0); (w == "struct" || w == "union") && p.peek(1) == "{" {
			// Members of a struct without a name are members of the outer one, too.
			p.next()
			p.members(owner)
		} else if p.isName(0) && p.peek(1) == "(" {
			p.expression(";", "}") // a macro
		} else {
			p.specifiers()
		}
		for p.more() && p.peek(0) != ";" && p.peek(0) != "}" {
			was := p.i
			if name, ok, _ := p.declarator(); ok {
				p.f.uses = append(p.f.uses, cUse{cToken: name, space: cMember, scope: p.scope, decl: true, owner: owner})
			}
			if p.accept(":") {
				p.expression(",", ";", "}")
			}
			if !p.accept(",") && p.i == was {
				p.expression(",", ";", "}")
				if p.i == was {
					break
				}
			}
		}
		p.accept(";")
		if p.i == start {
			p.next()
		}
	}
}

// declared notes that an ordinary name is declared here.
func (p *cParser) declared(t cToken, d cDecl) {
	d.off = t.off
	p.f.declare(p.scope, cOrdinary, t, d)
	p.f.uses = append(p.f.uses, cUse{cToken: t, scope: p.scope, decl: true})
}

// declarator parses what follows the specifiers and returns the name it declares. If that is a
// function, params is the scope of its parameters.
func (p *cParser) declarator() (name cToken, ok bool, params *cScope) {
	for p.more() {
		w := p.peek(0)
		switch {
		case w == "*" || w == "^" || cTypes[w]:
			p.next()
			continue
		case cGrouping[w]:
			p.next()
			p.group()
			continue
		case w == "(" && !ok && (p.peek(1) == "*" || p.peek(1) == "(" || p.peek(1) == "^" || p.isName(1) && p.peek(2) == ")" || p.peek(1) == "__attribute__"):
			p.next()
			name, ok, params = p.declarator()
			if !p.accept(")") {
				p.expression(")", ";")
				p.accept(")")
			}
			continue
		case w == "(":
			s := p.parameters()
			if params == nil {
				params = s
			}
			continue
		case w == "[":
			p.group()
			continue
		case p.isName(0) && !ok:
			name, ok = p.next(), true
			continue
		}
		break
	}
	return name, ok, params
}

func (p *cParser) parameters() *cScope {
	s := p.f.newScope(p.scope)
	p.in(s, func() {
		p.next()
		for p.more() && !p.accept(")") {
			start := p.i
			p.specifiers()
			if name, ok, _ := p.declarator(); ok {
				p.declared(name, cDecl{})
			}
			p.accept("...")
			if p.i == start && p.peek(0) != "," {
				p.expression(",", ")", "{", ";")
				if p.peek(0) == "{" || p.peek(0) == ";" {
					return
				}
			}
			p.accept(",")
		}
	})
	return s
}

// declaration parses a declaration or the definition of a function.
func (p *cParser) declaration() {
	d, ok := p.specifiers()
	if !ok && p.scope != p.f.root {
		p.expression(";", "}")
		p.accept(";")
		return
	}
	for p.more() && p.peek(0) != ";" && p.peek(0) != "}" {
		start := p.i
		name, named, params := p.declarator()
		if named {
			p.declared(name, d)
			if !d.object {
				p.f.types[name.text] = true
			}
		}
		for cGrouping[p.peek(0)] || p.isName(0) && params != nil && (p.peek(1) == "{" || p.peek(1) == ";" || p.peek(1) == "(") {
			grouping := cGrouping[p.peek(0)]
			t := p.next()
			if !grouping {
				p.use(cOrdinary, t)
			}
			if p.peek(0) == "(" {
				p.group()
			}
		}
		if params != nil && p.scope == p.f.root && p.peek(0) != "{" && p.declStart() {
			// The parameters of a function in the old style.
			p.in(params, func() {
				for p.more() && p.peek(0) != "{" && p.declStart() {
					p.declaration()
				}
			})
		}
		if params != nil && p.peek(0) == "{" {
			before := p.function
			p.function = params
			p.in(params, p.block)
			p.function = before
			return
		}
		if p.accept(":") {
			p.expression(",", ";", "}")
		}
		if p.accept("=") {
			p.expression(",", ";")
		}
		if !p.accept(",") && p.i == start {
			p.expression(",", ";", "}")
			if p.peek(0) == "{" || p.i == start {
				return
			}
		}
	}
	if p.scope == p.f.root || p.peek(0) == ";" {
		p.accept(";")
	}
}

func (p *cParser) block() {
	p.next()
	for p.more() && !p.accept("}") {
		p.statement()
	}
}

func (p *cParser) statement() {
	start := p.i
	defer func() {
		if p.i == start && p.more() {
			p.next()
		}
	}()
	w := p.peek(0)
	switch {
	case w == "{":
		p.in(p.f.newScope(p.scope), p.block)
	case w == "if" || w == "while" || w == "switch":
		p.next()
		if p.peek(0) == "(" {
			p.group()
		}
		p.statement()
	case w == "for":
		p.next()
		p.in(p.f.newScope(p.scope), func() {
			if p.accept("(") {
				if p.declStart() {
					p.declaration()
				} else {
					p.expression(";", ")")
					p.accept(";")
				}
				p.expression(";", ")")
				p.accept(";")
				p.expression(")")
				p.accept(")")
			}
			p.statement()
		})
	case w == "do" || w == "else":
		p.next()
		p.statement()
	case w == "goto":
		p.next()
		if p.isName(0) {
			t := p.next()
			p.f.uses = append(p.f.uses, cUse{cToken: t, space: cLabel, scope: p.function})
		}
	case w == "case" || w == "default":
		p.next()
		p.expression(":", ";", "}")
		p.accept(":")
	case w == "return" || w == "break" || w == "continue":
		p.next()
		p.expression(";", "}")
		p.accept(";")
	case w == ";":
		p.next()
	case p.isName(0) && p.peek(1) == ":":
		p.f.uses = append(p.f.uses, cUse{cToken: p.next(), space: cLabel, scope: p.function, decl: true})
		p.next()
	case p.isName(0) && p.peek(1) == "(" && p.macroLoop():
		p.use(cOrdinary, p.next())
		p.group()
		p.statement()
	case p.declStart():
		p.declaration()
	default:
		p.expression(";", "}")
		p.accept(";")
	}
}

// macroLoop reports whether a macro begins a statement here as for does.
func (p *cParser) macroLoop() bool {
	depth := 0
	for n := 1; p.peek(n) != ""; n++ {
		switch p.peek(n) {
		case "(":
			depth++
		case ")":
			if depth--; depth == 0 {
				w := p.peek(n + 1)
				return w == "{" || w != "" && cControl[w]
			}
		case ";", "{", "}":
			return false
		}
	}
	return false
}

// group parses something in parentheses, brackets or braces, if that comes next.
func (p *cParser) group() {
	closing := map[string]string{"(": ")", "[": "]", "{": "}"}[p.peek(0)]
	if closing == "" {
		return
	}
	if p.next().text == "(" && p.peek(0) == "{" { // a statement as an expression
		p.in(p.f.newScope(p.scope), p.block)
	}
	for p.more() && p.peek(0) != closing {
		start := p.i
		p.expression(closing)
		if p.i == start {
			break
		}
	}
	p.accept(closing)
}

// expression parses until one of some tokens.
func (p *cParser) expression(until ...string) {
	for p.more() && !slices.Contains(until, p.peek(0)) {
		w := p.peek(0)
		prev := ""
		if p.i > 0 {
			prev = p.toks[p.i-1].text
		}
		switch {
		case w == "(" || w == "[" || w == "{":
			p.group()
		case w == ")" || w == "]" || w == "}":
			return
		case w == "struct" || w == "union" || w == "enum":
			p.aggregate()
		case (w == "offsetof" || w == "__builtin_offsetof") && p.peek(1) == "(":
			p.next()
			p.next()
			p.expression(",", ")", ";")
			if p.accept(",") && p.isName(0) {
				p.use(cMember, p.next())
			}
			p.expression(")", ";")
			p.accept(")")
		case p.isName(0):
			t := p.next()
			if prev == "." || prev == "->" {
				p.use(cMember, t)
			} else {
				p.use(cOrdinary, t)
			}
		default:
			p.next()
		}
	}
}

// cProject is a set of C files.
type cProject struct {
	files    map[string]*cFile
	seen     map[string]map[string]bool
	suffixes map[string]string // headers by how an include names them
}

// parseCProject parses files, by path.
func parseCProject(sources map[string]string) cProject {
	types := make(map[string]bool)
	for _, src := range sources {
		for _, m := range reCTypedef.FindAllStringSubmatch(src, -1) {
			types[m[1]+m[2]] = true
		}
	}
	out := cProject{files: make(map[string]*cFile), seen: make(map[string]map[string]bool), suffixes: make(map[string]string)}
	for fp, src := range sources {
		out.files[fp] = parseC(fp, src, types)
	}
	return out
}

// sees returns the file and those of the project that it includes, directly or not.
func (p cProject) sees(filePath string) map[string]bool {
	if s := p.seen[filePath]; s != nil {
		return s
	}
	out := map[string]bool{filePath: true}
	todo := []string{filePath}
	for len(todo) > 0 {
		fp := todo[0]
		todo = todo[1:]
		for _, inc := range p.files[fp].includes {
			h := filepath.Join(filepath.Dir(fp), inc)
			if p.files[h] == nil {
				h = p.header(inc)
			}
			if h != "" && !out[h] {
				out[h] = true
				todo = append(todo, h)
			}
		}
	}
	p.seen[filePath] = out
	return out
}

// header finds a header of the project by how an include names it.
func (p cProject) header(inc string) string {
	if h, ok := p.suffixes[inc]; ok {
		return h
	}
	best := ""
	for fp := range p.files {
		if strings.HasSuffix(filepath.ToSlash(fp), "/"+path.Clean(inc)) && (best == "" || len(fp) < len(best) || len(fp) == len(best) && fp < best) {
			best = fp
		}
	}
	p.suffixes[inc] = best
	return best
}
