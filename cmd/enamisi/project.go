package main

import (
	"os"
	"path/filepath"
	"slices"
)

var buildFiles = []string{"go.work", "go.mod", "CMakeLists.txt", "GNUmakefile", "makefile", "Makefile", "pyproject.toml", "setup.py"}

// projectOf returns the project that the files in dir belong to: the repository, or else the
// outermost directory with a build file, or else dir. The directories in limits, and what contains
// them, are not projects.
func projectOf(dir string, limits ...string) string {
	project := dir
	for d := dir; !slices.ContainsFunc(limits, func(l string) bool { return contains(d, l) }); d = filepath.Dir(d) {
		for _, vcs := range []string{".git", ".hg", ".jj"} {
			git := filepath.Join(d, vcs)
			st, err := os.Stat(git)
			if err != nil {
				continue
			}
			// An empty .git is no repository.
			if entries, _ := os.ReadDir(git); !st.IsDir() || len(entries) > 0 {
				return d
			}
		}
		for _, name := range buildFiles {
			if st, err := os.Stat(filepath.Join(d, name)); err == nil && !st.IsDir() {
				project = d
			}
		}
		if filepath.Dir(d) == d {
			break
		}
	}
	return project
}

// contains reports whether a path is dir or in it.
func contains(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && (rel == "." || filepath.IsLocal(rel))
}
