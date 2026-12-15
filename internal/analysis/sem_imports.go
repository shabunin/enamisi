package analysis

import "github.com/shabunin/enamisi/internal/gosem"

// AddGoImport adds an import of importPath to Go source unless it is already imported. Only the
// import section is touched, so it works on a file that is being typed and does not parse yet.
func AddGoImport(src, importPath string) (string, bool) {
	return gosem.AddImport(src, "", importPath)
}
