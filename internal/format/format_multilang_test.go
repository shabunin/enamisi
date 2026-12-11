package format

import (
	"os/exec"
	"strings"
	"testing"
)

func TestMultiLangFormattersAndImportOrganizers(t *testing.T) {
	// 1. Python PEP 8 formatter & real AST import organizer
	pySrc := "import sys\nimport os\ndef a():\n\treturn len(sys.argv)   \n"
	pyFmt, _ := FormatFile("demo.py", pySrc)
	if !strings.Contains(pyFmt.Code, "    return len(sys.argv)") {
		t.Fatalf("expected 4-space tab expansion & trim, got:\n%s", pyFmt.Code)
	}
	if _, err := exec.LookPath("python3"); err == nil {
		org := OrganizePythonImports(pySrc)
		if org.Err != nil {
			t.Fatalf("OrganizePythonImports failed: %v", org.Err)
		}
		if strings.Contains(org.Code, "import os") || !strings.Contains(org.Code, "import sys") {
			t.Fatalf("expected unused `import os` removed and `import sys` kept, got:\n%s", org.Code)
		}
	}

	// 2. C formatter & #include organizer
	cSrc := "#include \"local.h\"\n#include <stdlib.h>\nint main(void) {\nif (1) {\nprintf(\"ok\\n\");\n}\nreturn 0;\n}\n"
	cOrg := OrganizeCIncludes(cSrc)
	if !strings.Contains(cOrg.Code, "#include <stdio.h>") {
		t.Fatalf("expected OrganizeCIncludes to add missing <stdio.h>, got:\n%s", cOrg.Code)
	}
	if strings.Index(cOrg.Code, "<stdio.h>") > strings.Index(cOrg.Code, `"local.h"`) {
		t.Fatalf("expected system headers sorted before local headers, got:\n%s", cOrg.Code)
	}
	cFmt, _ := FormatFile("demo.c", cOrg.Code)
	if !strings.Contains(cFmt.Code, "        printf") {
		t.Fatalf("expected nested C brace indentation, got:\n%s", cFmt.Code)
	}

	// 3. ASM column alignment formatter
	asmSrc := ".text\n.global _start\n_start:\nmov x0, #1 // stdout\nsvc #0\n"
	asmFmt, _ := FormatFile("demo.s", asmSrc)
	if !strings.Contains(asmFmt.Code, "    mov     x0, #1") || !strings.Contains(asmFmt.Code, "    svc     #0") {
		t.Fatalf("expected aligned ASM columns, got:\n%s", asmFmt.Code)
	}
}
