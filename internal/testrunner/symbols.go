package testrunner

import (
	"debug/elf"
	"debug/macho"
	"debug/pe"
	"sort"
	"strings"
)

// symbolTable maps the code addresses of a program to names.
type symbolTable struct {
	addrs   []uint64
	names   []string
	end     uint64 // of the code
	dynamic bool   // the program is loaded at a random address
}

// machoStab are the bits of the type of a symbol that say that it is there for debuggers only.
const machoStab = 0xe0

func readSymbols(path string) (*symbolTable, error) {
	t := &symbolTable{}
	if f, err := elf.Open(path); err == nil {
		defer f.Close()
		syms, err := f.Symbols()
		if err != nil {
			return nil, err
		}
		t.dynamic = f.Type == elf.ET_DYN
		for _, s := range syms {
			typ := elf.ST_TYPE(s.Info)
			if int(s.Section) >= len(f.Sections) || s.Name == "" || typ != elf.STT_FUNC && typ != elf.STT_NOTYPE {
				continue
			}
			sec := f.Sections[s.Section]
			if sec.Flags&elf.SHF_EXECINSTR != 0 {
				t.add(s.Value, s.Name)
				t.end = max(t.end, sec.Addr+sec.Size)
			}
		}
	} else if f, err := macho.Open(path); err == nil {
		defer f.Close()
		if f.Symtab != nil {
			for _, s := range f.Symtab.Syms {
				if s.Sect == 1 && s.Type&machoStab == 0 { // __text
					t.add(s.Value, strings.TrimPrefix(s.Name, "_"))
				}
			}
		}
		if sec := f.Section("__text"); sec != nil {
			t.end = sec.Addr + sec.Size
		}
	} else if f, err := pe.Open(path); err == nil {
		defer f.Close()
		t.dynamic = true // an address is counted from where the program is loaded
		for _, s := range f.Symbols {
			if strings.HasPrefix(s.Name, ".") { // a section
				continue
			}
			if n := int(s.SectionNumber); n >= 1 && n <= len(f.Sections) && f.Sections[n-1].Name == ".text" {
				t.add(uint64(f.Sections[n-1].VirtualAddress+s.Value), s.Name)
				t.end = uint64(f.Sections[n-1].VirtualAddress + f.Sections[n-1].VirtualSize)
			}
		}
	} else {
		return nil, err
	}
	sort.Sort(t)
	return t, nil
}

func (t *symbolTable) add(addr uint64, name string) {
	t.addrs = append(t.addrs, addr)
	t.names = append(t.names, name)
}

func (t *symbolTable) Len() int           { return len(t.addrs) }
func (t *symbolTable) Less(i, j int) bool { return t.addrs[i] < t.addrs[j] }
func (t *symbolTable) Swap(i, j int) {
	t.addrs[i], t.addrs[j] = t.addrs[j], t.addrs[i]
	t.names[i], t.names[j] = t.names[j], t.names[i]
}

// name returns the function that contains addr, or "".
func (t *symbolTable) name(addr uint64) string {
	i := sort.Search(len(t.addrs), func(i int) bool { return t.addrs[i] > addr })
	if i == 0 || addr >= t.end {
		return ""
	}
	return t.names[i-1]
}

func (t *symbolTable) address(name string) (uint64, bool) {
	for i, n := range t.names {
		if n == name {
			return t.addrs[i], true
		}
	}
	return 0, false
}

// instructionCounts says how often each address was executed.
type instructionCounts struct {
	at   map[uint64]uint64
	base uint64 // where the program was loaded
}

func (c instructionCounts) slide(t *symbolTable) uint64 {
	if t.dynamic {
		return c.base
	}
	return 0
}
