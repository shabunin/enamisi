package config

import (
	"slices"
	"strings"
	"testing"
)

func TestKeysAreReadAsTheTerminalSendsThem(t *testing.T) {
	for in, want := range map[string][]string{
		"gT":            {"g", "T"},
		"<Space>lp":     {" ", "l", "p"},
		"<C-p>":         {"\x10"},
		"<c-w>":         {"\x17"},
		"<C-Space>":     {"\x00"},
		"<C-]>":         {"\x1d"},
		"<A-x>":         {"\x1bx"},
		"<M-X>":         {"\x1bX"},
		"<A-S-x>":       {"\x1bX"},
		"<S-Tab>":       {"\x1b[Z"},
		"<CR><Esc><BS>": {"\r", "\x1b", "\x7f"},
		"<F1><F5><F12>": {"\x1bOP", "\x1b[15~", "\x1b[24~"},
		"<C-Up>":        {"\x1b[1;5A"},
		"<S-Left>":      {"\x1b[1;2D"},
		"<A-Down>":      {"\x1b[1;3B"},
		"<C-PageDown>":  {"\x1b[6;5~"},
		"<C-F5>":        {"\x1b[15;5~"},
		"<S-F1>":        {"\x1b[1;2P"},
		"<lt>a":         {"<", "a"},
		"a<b":           {"a", "<", "b"},
		"é":             {"é"},
		"<Nop>":         nil,
	} {
		got, err := ParseKeys(in)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%q is %q (%v), want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"<Foo>", "<X-a>", "<C-é>"} {
		if _, err := ParseKeys(bad); err == nil {
			t.Errorf("%q is read", bad)
		}
	}
}

func TestKeymapIsRead(t *testing.T) {
	km, problems := ParseKeymap([]byte(`{
		"_note": "anything",
		"normal": {"H": "gT", "<F5>": ":run<CR>", "x": "<Nop>", "<Bad>": "a"},
		"insert": {"jk": "<Esc>"},
		"nowhere": {"a": "b"}
	}`))
	if len(problems) != 2 || !strings.Contains(problems[0]+problems[1], "nowhere") || !strings.Contains(problems[0]+problems[1], "<Bad>") {
		t.Fatalf("problems: %q", problems)
	}
	n := km["normal"]
	if len(n) != 3 {
		t.Fatalf("normal: %+v", n)
	}
	find := func(src string) KeyBinding {
		for _, b := range n {
			if b.Source == src {
				return b
			}
		}
		t.Fatalf("no %s", src)
		return KeyBinding{}
	}
	if b := find("H"); !slices.Equal(b.Do, []string{"g", "T"}) {
		t.Errorf("H: %+v", b)
	}
	if b := find("<F5>"); b.Command != "run" || b.Do != nil {
		t.Errorf("<F5>: %+v", b)
	}
	if b := find("x"); b.Command != "" || len(b.Do) != 0 {
		t.Errorf("x: %+v", b)
	}
	if ins := km["insert"]; len(ins) != 1 || !slices.Equal(ins[0].Keys, []string{"j", "k"}) || !slices.Equal(ins[0].Do, []string{"\x1b"}) {
		t.Errorf("insert: %+v", ins)
	}
	if km, problems := ParseKeymap([]byte(KeysTemplate())); len(problems) != 0 || len(km) != 0 {
		t.Errorf("the template: %v %v", km, problems)
	}
}

func TestKeysAreWrittenAsTheyAreRead(t *testing.T) {
	for _, s := range []string{"gT", "<Space>lp", "<C-p>", "<C-Space>", "<C-]>", "<A-x>", "<S-Tab>", "<CR><Esc><BS>",
		"<F1><F5><F12>", "<C-Up>", "<S-Left>", "<A-Down>", "<C-PageDown>", "<C-F5>", "<S-F1>", "<lt>a", "é", "<A-Space>", "<C-S-Up>"} {
		keys, err := ParseKeys(s)
		if err != nil {
			t.Fatal(s, err)
		}
		if got := FormatKeys(keys); got != s {
			t.Errorf("%q is written %q", s, got)
		}
	}
}
