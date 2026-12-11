package gosem

import (
	"path/filepath"
	"strings"
	"testing"
)

// extractIn runs fn on a file in which «this» is selected, and returns the new content.
func extractIn(t *testing.T, src string, fn func(s *Snapshot, file string, span Span) (*Change, error)) (string, error) {
	t.Helper()
	at := func(off int) (line, col int) {
		return strings.Count(src[:off], "\n"), off - strings.LastIndex(src[:off], "\n") - 1
	}
	var span Span
	a := strings.Index(src, "«")
	src = strings.Replace(src, "«", "", 1)
	b := strings.Index(src, "»")
	src = strings.Replace(src, "»", "", 1)
	if a < 0 || b < 0 {
		t.Fatal("nothing is selected")
	}
	span.Line, span.Col = at(a)
	span.EndLine, span.EndCol = at(b)
	root := writeTree(t, map[string]string{"go.mod": "module sample\n\ngo 1.24\n", "a.go": src})
	s := New(Options{Root: root}).Snapshot(nil)
	file := filepath.Join(root, "a.go")
	c, err := fn(s, file, span)
	if err != nil {
		return "", err
	}
	out, err := s.Apply(c)
	if err != nil {
		t.Fatal(err)
	}
	return out[file], nil
}

func TestExtractFunction(t *testing.T) {
	const head = "package sample\n\n"
	for _, c := range []struct{ name, src, want, err string }{
		{"parameters and a result",
			"func f(a, b int) int {\n«	sum := a\n	for i := 0; i < b; i++ {\n		sum += i // add\n	}\n»	return sum\n}\n",
			"func f(a, b int) int {\n	sum := helper(a, b)\n	return sum\n}\n\nfunc helper(a int, b int) int {\n	sum := a\n	for i := 0; i < b; i++ {\n		sum += i // add\n	}\n	return sum\n}\n", ""},
		{"a variable that is changed",
			"func f() int {\n	n, m := 1, 2\n	«n += m»\n	return n\n}\n",
			"func f() int {\n	n, m := 1, 2\n	n = helper(n, m)\n	return n\n}\n\nfunc helper(n int, m int) int {\n	n += m\n	return n\n}\n", ""},
		{"nothing comes back",
			"func f(n int) {\n	if n > 0 {\n		«println(n)\n		println(n + 1)»\n	}\n}\n\nvar after int\n",
			"func f(n int) {\n	if n > 0 {\n		helper(n)\n	}\n}\n\nfunc helper(n int) {\n	println(n)\n	println(n + 1)\n}\n\nvar after int\n", ""},
		{"an expression",
			"func f(a, b float64) bool { return «a*a + b*b» > 1 }\n",
			"func f(a, b float64) bool { return helper(a, b) > 1 }\n\nfunc helper(a float64, b float64) float64 {\n	return a*a + b*b\n}\n", ""},
		{"a method",
			"type T struct{ n int }\n\nfunc (t *T) f(k int) {\n	«t.n += k»\n}\n",
			"type T struct{ n int }\n\nfunc (t *T) f(k int) {\n	t.helper(k)\n}\n\nfunc (t *T) helper(k int) {\n	t.n += k\n}\n", ""},
		{"a method that does not need its receiver",
			"type T struct{ n int }\n\nfunc (t *T) f(k int) {\n	«println(k)»\n	t.n = k\n}\n",
			"type T struct{ n int }\n\nfunc (t *T) f(k int) {\n	helper(k)\n	t.n = k\n}\n\nfunc helper(k int) {\n	println(k)\n}\n", ""},
		{"it always returns",
			"func f(a int) (int, error) {\n	if a > 1 {\n		«b := a * 2\n		return b, nil»\n	}\n	return 0, nil\n}\n",
			"func f(a int) (int, error) {\n	if a > 1 {\n		return helper(a)\n	}\n	return 0, nil\n}\n\nfunc helper(a int) (int, error) {\n	b := a * 2\n	return b, nil\n}\n", ""},
		{"the end of a function without results",
			"func f(a int) {\n	println()\n	«if a > 1 {\n		return\n	}\n	println(a)»\n}\n",
			"func f(a int) {\n	println()\n	helper(a)\n}\n\nfunc helper(a int) {\n	if a > 1 {\n		return\n	}\n	println(a)\n}\n", ""},
		{"it may return",
			"func f(a int) {\n	«if a > 1 {\n		return\n	}»\n	println(a)\n}\n",
			"func f(a int) {\n	if helper(a) {\n		return\n	}\n	println(a)\n}\n\nfunc helper(a int) bool {\n	if a > 1 {\n		return true\n	}\n	return false\n}\n", ""},
		{"it may return a value, and sets a variable",
			"func f(a int) string {\n	«b := a * 2\n	if b > 1 {\n		return \"x\"\n	}»\n	return string(rune(b))\n}\n",
			"func f(a int) string {\n	b, result, done := helper(a)\n	if done {\n		return result\n	}\n	return string(rune(b))\n}\n\nfunc helper(a int) (int, string, bool) {\n	b := a * 2\n	if b > 1 {\n		return 0, \"x\", true\n	}\n	return b, \"\", false\n}\n", ""},
		{"it returns with an error",
			"func g() (int, error) { return 0, nil }\n\nfunc f() (string, error) {\n	«n, err := g()\n	if err != nil {\n		return \"\", err\n	}\n	n++»\n	_, err = g()\n	return string(rune(n)), err\n}\n",
			"func g() (int, error) { return 0, nil }\n\nfunc f() (string, error) {\n	n, err := helper()\n	if err != nil {\n		return \"\", err\n	}\n	_, err = g()\n	return string(rune(n)), err\n}\n\nfunc helper() (int, error) {\n	n, err := g()\n	if err != nil {\n		return 0, err\n	}\n	n++\n	return n, nil\n}\n", ""},
		{"it only returns with an error",
			"func g() error { return nil }\n\nfunc f() error {\n	«if err := g(); err != nil {\n		return err\n	}\n	println()»\n	return nil\n}\n",
			"func g() error { return nil }\n\nfunc f() error {\n	if err := helper(); err != nil {\n		return err\n	}\n	return nil\n}\n\nfunc helper() error {\n	if err := g(); err != nil {\n		return err\n	}\n	println()\n	return nil\n}\n", ""},
		{"the error may be nil",
			"func g() error { return nil }\n\nfunc f(c bool) error {\n	«if c {\n		return g()\n	}»\n	println()\n	return nil\n}\n",
			"func g() error { return nil }\n\nfunc f(c bool) error {\n	if result, done := helper(c); done {\n		return result\n	}\n	println()\n	return nil\n}\n\nfunc helper(c bool) (error, bool) {\n	if c {\n		return g(), true\n	}\n	return nil, false\n}\n", ""},
		{"an outer err that is used later keeps its value",
			"func g() error { return nil }\n\nfunc f() error {\n	err := g()\n	«if e := g(); e != nil {\n		return e\n	}\n	k := 1»\n	println(k)\n	return err\n}\n",
			"func g() error { return nil }\n\nfunc f() error {\n	err := g()\n	k, result, done := helper()\n	if done {\n		return result\n	}\n	println(k)\n	return err\n}\n\nfunc helper() (int, error, bool) {\n	if e := g(); e != nil {\n		return 0, e, true\n	}\n	k := 1\n	return k, nil, false\n}\n", ""},
		{"named results",
			"func f(a int) (n int, ok bool) {\n	«if a > 1 {\n		n = a\n		return\n	}»\n	return 1, true\n}\n",
			"func f(a int) (n int, ok bool) {\n	n, result1, result2, done := helper(a, n, ok)\n	if done {\n		return result1, result2\n	}\n	return 1, true\n}\n\nfunc helper(a int, n int, ok bool) (int, int, bool, bool) {\n	if a > 1 {\n		n = a\n		return 0, n, ok, true\n	}\n	return n, 0, false, false\n}\n", ""},
		{"a variable of an outer block is only set",
			"func f(c bool) int {\n	var n int\n	if c {\n		«n = 5\n		println(n)»\n	}\n	return n\n}\n",
			"func f(c bool) int {\n	var n int\n	if c {\n		n = helper()\n	}\n	return n\n}\n\nfunc helper() int {\n	n := 5\n	println(n)\n	return n\n}\n", ""},
		{"a new and an outer variable",
			"func f(c bool) int {\n	var n int\n	if c {\n		«m := 5\n		n += m»\n		println(m)\n	}\n	return n\n}\n",
			"func f(c bool) int {\n	var n int\n	if c {\n		var m int\n		n, m = helper(n)\n		println(m)\n	}\n	return n\n}\n\nfunc helper(n int) (int, int) {\n	m := 5\n	n += m\n	return n, m\n}\n", ""},
		{"a loop sees what was set",
			"func f() {\n	n := 0\n	for n < 5 {\n		«n++»\n	}\n}\n",
			"func f() {\n	n := 0\n	for n < 5 {\n		n = helper(n)\n	}\n}\n\nfunc helper(n int) int {\n	n++\n	return n\n}\n", ""},
		{"a variable whose address is taken",
			"import \"strings\"\n\nfunc f() string {\n	var b strings.Builder\n	«b.WriteString(\"a\")\n	g(&b)»\n	return b.String()\n}\n\nfunc g(b *strings.Builder) {}\n",
			"import \"strings\"\n\nfunc f() string {\n	var b strings.Builder\n	helper(&b)\n	return b.String()\n}\n\nfunc helper(b *strings.Builder) {\n	b.WriteString(\"a\")\n	g(b)\n}\n\nfunc g(b *strings.Builder) {}\n", ""},
		{"a variable that a function literal sets",
			"func f() int {\n	n := 1\n	«func() { n = n * 2 }()»\n	return n\n}\n",
			"func f() int {\n	n := 1\n	helper(&n)\n	return n\n}\n\nfunc helper(n *int) {\n	func() { *n = *n * 2 }()\n}\n", ""},
		{"in a function literal",
			"func f() func() error {\n	k := 1\n	return func() error {\n		«if k > 1 {\n			return nil\n		}\n		println(k)\n		return nil»\n	}\n}\n",
			"func f() func() error {\n	k := 1\n	return func() error {\n		return helper(k)\n	}\n}\n\nfunc helper(k int) error {\n	if k > 1 {\n		return nil\n	}\n	println(k)\n	return nil\n}\n", ""},
		{"type parameters",
			"func f[K comparable, V any](m map[K]V, k K) V {\n	«v := m[k]\n	println(len(m))»\n	return v\n}\n",
			"func f[K comparable, V any](m map[K]V, k K) V {\n	v := helper(m, k)\n	return v\n}\n\nfunc helper[K comparable, V any](m map[K]V, k K) V {\n	v := m[k]\n	println(len(m))\n	return v\n}\n", ""},
		{"a generic receiver",
			"type L[T any] struct{ list []T }\n\nfunc (l *L[T]) f() T {\n	«var zero T\n	l.list = append(l.list, zero)»\n	return zero\n}\n",
			"type L[T any] struct{ list []T }\n\nfunc (l *L[T]) f() T {\n	zero := l.helper()\n	return zero\n}\n\nfunc (l *L[T]) helper() T {\n	var zero T\n	l.list = append(l.list, zero)\n	return zero\n}\n", ""},
		{"comments and types of other packages",
			"import \"net/http\"\n\nfunc f(r *http.Request) {\n	c := r.Header\n	«// the header\n	c.Set(\"a\", `x\ny`)\n	// and that's it»\n}\n",
			"import \"net/http\"\n\nfunc f(r *http.Request) {\n	c := r.Header\n	helper(c)\n}\n\nfunc helper(c http.Header) {\n	// the header\n	c.Set(\"a\", `x\ny`)\n	// and that's it\n}\n", ""},
		{"a type that is not imported",
			"import \"net/http\"\n\nfunc f(r *http.Request) {\n	u := r.URL\n	«println(u.Path)»\n}\n",
			"import (\n	\"net/http\"\n	\"net/url\"\n)\n\nfunc f(r *http.Request) {\n	u := r.URL\n	helper(u)\n}\n\nfunc helper(u *url.URL) {\n	println(u.Path)\n}\n", ""},
		{"a variable that is set to nil", "func f(c bool) []int {\n	var n []int\n	if c {\n		«n = nil\n		println(n)»\n	}\n	return n\n}\n",
			"func f(c bool) []int {\n	var n []int\n	if c {\n		n = helper()\n	}\n	return n\n}\n\nfunc helper() []int {\n	var n []int\n	n = nil\n	println(n)\n	return n\n}\n", ""},
		{"cases", "func f(n int) {\n	switch n {\n	«case 1:\n		println()»\n	}\n}\n", "", "whole statements"},
		{"a local type", "func f() {\n	type T int\n	var t T\n	«println(t)»\n}\n", "", "declared in the function"},
		{"break", "func f() {\n	for {\n		«if true {\n			break\n		}»\n	}\n}\n", "", "break leaves the selection"},
		{"a loop of its own", "func f() {\n	«for {\n		if true {\n			break\n		}\n	}»\n}\n", "func f() {\n	helper()\n}\n\nfunc helper() {\n	for {\n		if true {\n			break\n		}\n	}\n}\n", ""},
		{"defer", "func f() {\n	«defer println()»\n	println()\n}\n", "", "too early"},
		{"half a statement", "func f() {\n	«x := 1\n	if x» > 1 {\n	}\n}\n", "", "select an expression or whole statements"},
		{"a name that is taken", "func helper() {}\n\nfunc f() {\n	«println()»\n}\n", "", "there is a helper already"},
		{"outside of a function", "var x = «1 + 2»\n", "", "body of a function"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := extractIn(t, head+c.src, func(s *Snapshot, file string, span Span) (*Change, error) {
				return s.ExtractFunction(file, span, "helper")
			})
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Fatalf("err = %v, want %q; got\n%s", err, c.err, got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != head+c.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, head+c.want)
			}
		})
	}
}

func TestExtractVariable(t *testing.T) {
	const head = "package sample\n\n"
	for _, c := range []struct{ name, src, want, err string }{
		{"an argument", "func f(a int) {\n	println(«a + 1», 2)\n}\n", "func f(a int) {\n	v := a + 1\n	println(v, 2)\n}\n", ""},
		{"under the cursor", "func f(a int) {\n	println(«a + »1, 2)\n}\n", "func f(a int) {\n	v := a + 1\n	println(v, 2)\n}\n", ""},
		{"a constant", "func f(a float64) {\n	println(a * «3.14»)\n}\n", "func f(a float64) {\n	const v = 3.14\n	println(a * v)\n}\n", ""},
		{"a condition", "func f(s []int) {\n	if x := 1; x > 0 && «len(s)» > 2 {\n	}\n}\n", "func f(s []int) {\n	v := len(s)\n	if x := 1; x > 0 && v > 2 {\n	}\n}\n", ""},
		{"a call", "func f() int {\n	«f()»\n	return 0\n}\n", "func f() int {\n	v := f()\n	return 0\n}\n", ""},
		{"in a function literal", "func f() func(int) {\n	return func(n int) { println(«n * 2») }\n}\n", "func f() func(int) {\n	return func(n int) { v := n * 2\n	println(v) }\n}\n", ""},
		{"at package level", "// T is it.\nvar T = []string{«name()»}\n\nfunc name() string { return \"\" }\n", "var v = name()\n\n// T is it.\nvar T = []string{v}\n\nfunc name() string { return \"\" }\n", ""},
		{"a loop", "func f(s []int) {\n	for i := 0; i < «len(s)»; i++ {\n	}\n}\n", "", "every iteration"},
		{"a guarded expression", "func f(s []int) {\n	if len(s) > 0 && «s[0]» > 2 {\n	}\n}\n", "", "only if"},
		{"a variable of the statement", "func f(s []int) {\n	if x := len(s); «x + 1» > 2 {\n	}\n}\n", "", "x is declared in the same statement"},
		{"an assignment", "func f(s []int) {\n	«s[0]» = 1\n}\n", "", "assigned"},
		{"a name that is taken", "func f(v int) {\n	println(«v + 1»)\n}\n", "", "there is a v already"},
		{"several results", "func g() (int, int) { return 1, 2 }\n\nfunc f() {\n	println(«g()»)\n}\n", "", "several results"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := extractIn(t, head+c.src, func(s *Snapshot, file string, span Span) (*Change, error) {
				return s.ExtractVariable(file, span, "v")
			})
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Fatalf("err = %v, want %q; got\n%s", err, c.err, got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != head+c.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, head+c.want)
			}
		})
	}
}
