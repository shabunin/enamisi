package analysis

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func told(diags []Diagnostic) string {
	var out []string
	for _, d := range diags {
		out = append(out, fmt.Sprintf("%d:%d %s %s", d.Line, d.Col, d.Code, d.Message))
	}
	return strings.Join(out, "\n")
}

func TestUnusedFunctionsAreToldWhereTheyAre(t *testing.T) {
	file := "/work/shapes.go"
	src := "package shapes\n\nfunc Area(s Square) int { return s.Side * s.Side }\n\nfunc (c *Circle) grow() { c.R++ }\n\nfunc (l List[T]) Len() int { return len(l) }\n\nfunc Map[T any](in []T) []T { return in }\n"
	funcs := []UnusedFunc{
		{File: file, Line: 3, Name: "Area"}, {File: file, Line: 5, Name: "Circle.grow"}, {File: file, Line: 7, Name: "List.Len"},
		{File: file, Line: 9, Name: "Map"}, {File: file, Line: 11, Name: "Gone"}, {File: "/work/other.go", Line: 3, Name: "Area"},
	}
	want := `3:6 GO-UNUSED-FUNC function Area is never called: nothing in the project reaches it
5:18 GO-UNUSED-FUNC method Circle.grow is never called: nothing in the project reaches it
7:18 GO-UNUSED-FUNC method List.Len is never called: nothing in the project reaches it
9:6 GO-UNUSED-FUNC function Map is never called: nothing in the project reaches it`
	if got := told(UnusedFuncDiagnostics(file, src, funcs)); got != want {
		t.Errorf("told:\n%s\nwant:\n%s", got, want)
	}
	// They are found by name: where they are now, and not at all once they are gone.
	moved := "// Package shapes.\n" + strings.Replace(src, "func (c *Circle) grow() { c.R++ }\n", "", 1)
	got := told(UnusedFuncDiagnostics(file, moved, funcs))
	if !strings.HasPrefix(got, "4:6 GO-UNUSED-FUNC function Area") || strings.Contains(got, "grow") || strings.Count(got, "\n") != 2 {
		t.Errorf("after an edit:\n%s", got)
	}
}

// govulncheckSays is what govulncheck prints, cut short: the vulnerabilities it knows of in what
// the module requires, and where it met them: in a module, in a package, in a call.
const govulncheckSays = `{"config":{"protocol_version":"v1.0.0","scanner_name":"govulncheck","scan_level":"symbol"}}
{"progress":{"message":"Fetching vulnerabilities from the database..."}}
{"osv":{"id":"GO-2021-0113","summary":"Out-of-bounds read in golang.org/x/text/language"}}
{"osv":{"id":"GO-2022-1059","summary":"Denial of service via crafted Accept-Language header in golang.org/x/text/language"}}
{"osv":{"id":"GO-2026-5970","summary":"Infinite loop on invalid input in golang.org/x/text"}}
{"finding":{"osv":"GO-2021-0113","fixed_version":"v0.3.7","trace":[{"module":"golang.org/x/text","version":"v0.3.5"}]}}
{"finding":{"osv":"GO-2026-5970","fixed_version":"v0.39.0","trace":[{"module":"golang.org/x/text","version":"v0.3.5"}]}}
{"finding":{"osv":"GO-2022-1059","fixed_version":"v0.3.8","trace":[{"module":"golang.org/x/text","version":"v0.3.5","package":"golang.org/x/text/language"}]}}
{"finding":{"osv":"GO-2022-1059","fixed_version":"v0.3.8","trace":[
  {"module":"golang.org/x/text","version":"v0.3.5","package":"golang.org/x/text/language","function":"ParseAcceptLanguage","position":{"filename":"language/parse.go","line":144,"column":6}},
  {"module":"vulnsample","package":"vulnsample","function":"main","position":{"filename":"main.go","offset":129,"line":11,"column":46}}]}}
{"finding":{"osv":"GO-2021-0113","fixed_version":"v0.3.7","trace":[
  {"module":"golang.org/x/text","version":"v0.3.5","package":"golang.org/x/text/language","function":"ParseAcceptLanguage","position":{"filename":"language/parse.go","line":144,"column":6}},
  {"module":"vulnsample","package":"vulnsample","function":"main","position":{"filename":"main.go","offset":129,"line":11,"column":46}}]}}
{"finding":{"osv":"GO-2024-2687","fixed_version":"v1.21.9","trace":[
  {"module":"stdlib","version":"v1.21.0","package":"net/http","function":"ListenAndServe","receiver":"*Server","position":{"filename":"src/net/http/server.go","line":3000,"column":18}},
  {"module":"vulnsample","package":"vulnsample","function":"serve","position":{"filename":"serve.go","line":7,"column":5}}]}}
`

func TestVulnerabilitiesThatTheCodeReaches(t *testing.T) {
	root := "/work/vulnsample"
	vulns, err := parseGovulncheck([]byte(govulncheckSays), root)
	if err != nil {
		t.Fatal(err)
	}
	// Only those that a call reaches: GO-2026-5970 is in a module that is required, and no more.
	var got []string
	for _, v := range vulns {
		got = append(got, fmt.Sprintf("%s %s@%s→%s %s %s:%d", v.ID, v.Module, v.Version, v.Fixed, v.Symbol, filepath.Base(v.File), v.Line))
	}
	want := `GO-2022-1059 golang.org/x/text@v0.3.5→v0.3.8 ParseAcceptLanguage main.go:11
GO-2021-0113 golang.org/x/text@v0.3.5→v0.3.7 ParseAcceptLanguage main.go:11
GO-2024-2687 stdlib@v1.21.0→v1.21.9 Server.ListenAndServe serve.go:7`
	if strings.Join(got, "\n") != want {
		t.Fatalf("reached:\n%s\nwant:\n%s", strings.Join(got, "\n"), want)
	}

	main := "package main\n\nimport (\n\t\"fmt\"\n\t\"os\"\n\n\t\"golang.org/x/text/language\"\n)\n\nfunc main() {\n\ttags, _, err := language.ParseAcceptLanguage(os.Args[1])\n\tfmt.Println(tags, err)\n}\n"
	want = `11:27 GO-VULN GO-2022-1059: Denial of service via crafted Accept-Language header in golang.org/x/text/language (golang.org/x/text v0.3.5, fixed in v0.3.8)
11:27 GO-VULN GO-2021-0113: Out-of-bounds read in golang.org/x/text/language (golang.org/x/text v0.3.5, fixed in v0.3.7)`
	if got := told(GoVulnDiagnostics(filepath.Join(root, "main.go"), main, root, vulns)); got != want {
		t.Errorf("in main.go:\n%s\nwant:\n%s", got, want)
	}
	// A line that calls it no longer is not told of.
	if got := told(GoVulnDiagnostics(filepath.Join(root, "main.go"), strings.Replace(main, "language.ParseAcceptLanguage(os.Args[1])", "nil, nil, error(nil)", 1), root, vulns)); got != "" {
		t.Errorf("after the call is gone:\n%s", got)
	}
	serve := "package main\n\nimport \"net/http\"\n\nfunc serve() {\n\tsrv := &http.Server{}\n\t_ = srv.ListenAndServe()\n}\n"
	want = `7:10 GO-VULN GO-2024-2687: a known vulnerability in Server.ListenAndServe (the standard library v1.21.0, fixed in v1.21.9)`
	if got := told(GoVulnDiagnostics(filepath.Join(root, "serve.go"), serve, root, vulns)); got != want {
		t.Errorf("in serve.go:\n%s\nwant:\n%s", got, want)
	}
	// What is required says how many it has, and which version is free of them all.
	mod := "module vulnsample\n\ngo 1.21\n\nrequire golang.org/x/text v0.3.5\n\nrequire (\n\tgolang.org/x/mod v0.1.0 // indirect\n)\n"
	want = `5:9 GO-VULN golang.org/x/text v0.3.5 has 2 vulnerabilities that the code reaches: GO-2022-1059, GO-2021-0113; fixed in v0.3.8`
	if got := told(GoVulnDiagnostics(filepath.Join(root, "go.mod"), mod, root, vulns)); got != want {
		t.Errorf("in go.mod:\n%s\nwant:\n%s", got, want)
	}
	if _, err := parseGovulncheck([]byte(`{"finding": `), root); err == nil {
		t.Error("what is cut off is read without an error")
	}
	if !laterVersion("v1.10.0", "v1.9.2") || laterVersion("v0.3.7", "v0.3.8") || laterVersion("v1.2.3", "v1.2.3") {
		t.Error("which version is later")
	}
}

// With CHARM_IDE_ONLINE set, govulncheck itself is asked: it fetches the list from vuln.go.dev,
// and what the sample requires from the module proxy.
func TestGovulncheckItself(t *testing.T) {
	if os.Getenv("CHARM_IDE_ONLINE") == "" || !HasGovulncheck() {
		t.Skip("needs CHARM_IDE_ONLINE=1 and govulncheck")
	}
	root := t.TempDir()
	for name, src := range map[string]string{
		"go.mod":  "module vulnsample\n\ngo 1.21\n\nrequire golang.org/x/text v0.3.5\n",
		"go.sum":  "golang.org/x/text v0.3.5 h1:i6eZZ+zk0SOf0xgBpEpPD18qWcJda6q1sxt3S0kzyUQ=\ngolang.org/x/text v0.3.5/go.mod h1:5Zoc/QRtKVWzQhOtBMvqHzDpF6irO9z98xDceosuGiQ=\ngolang.org/x/tools v0.0.0-20180917221912-90fa682c2a6e/go.mod h1:n7NCudcB/nEzxVGmLbDWY5pfWTLqBcC2KZ6jyYvM4mQ=\n",
		"main.go": "package main\n\nimport (\n\t\"fmt\"\n\t\"os\"\n\n\t\"golang.org/x/text/language\"\n)\n\nfunc main() {\n\ttags, _, err := language.ParseAcceptLanguage(os.Args[1])\n\tfmt.Println(tags, err)\n}\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	vulns, err := FindGoVulnerabilities(root)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, v := range vulns {
		if v.File != filepath.Join(root, "main.go") || v.Line != 11 || v.Module != "golang.org/x/text" {
			t.Errorf("reached: %+v", v)
		}
		ids[v.ID] = true
	}
	if !ids["GO-2021-0113"] || !ids["GO-2022-1059"] {
		t.Errorf("reached: %v", ids)
	}
}

func TestGoModuleRoot(t *testing.T) {
	root := t.TempDir()
	deep := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := GoModuleRoot(filepath.Join(deep, "x.go")); got != "" && !strings.HasPrefix(root, got) {
		t.Errorf("no go.mod: %q", got)
	}
	if err := os.WriteFile(filepath.Join(root, "a", "go.mod"), []byte("module a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := GoModuleRoot(filepath.Join(deep, "x.go")); got != filepath.Join(root, "a") {
		t.Errorf("the module of a file two directories down: %q", got)
	}
	if got := GoModuleRoot("x.go"); got != "" {
		t.Errorf("a path that is not whole: %q", got)
	}
}
