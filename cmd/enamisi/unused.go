package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/shabunin/enamisi/internal/deadcode"
)

// runUnusedCLI prints the functions of the Go module in a directory that nothing can reach. The
// editor starts itself this way, for the work to be done and its memory given back in a process
// of its own: with --json the answer is one object, with "funcs" or with "error".
func runUnusedCLI(args []string) {
	asJSON, dir := false, "."
	for _, a := range args {
		if a == "--json" || a == "-j" {
			asJSON = true
		} else {
			dir = a
		}
	}
	funcs, err := deadcode.Find(dir)
	if asJSON {
		answer := struct {
			Funcs []deadcode.Func `json:"funcs"`
			Error string          `json:"error,omitempty"`
		}{Funcs: funcs}
		if err != nil {
			answer.Error = err.Error()
		}
		_ = json.NewEncoder(os.Stdout).Encode(answer)
		return
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Refused:", err)
		os.Exit(1)
	}
	for _, f := range funcs {
		fmt.Printf("%s:%d:%d: nothing reaches %s\n", f.File, f.Line, f.Col, f.Name)
	}
}
