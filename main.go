// cueticule is a thin, queryable skin over a CUE knowledge base.
//
// Usage:
//
//	cueticule index [-pkg name] [-cuepkg name] [-o file] <dir>
//	cueticule query [-pkg name] [-f termfile] <dir|file> [term]
//
// index writes a self-described CUE index of the KB (schema + data).
// query unifies a CUE term with the whole KB and prints the result, projected
// onto the shape of the term. Because the index is itself a CUE package, query
// works on the index file as well as on the KB.
package main

import (
	"fmt"
	"os"
)

const usage = `cueticule — a thin, queryable skin over a CUE knowledge base

usage:
  cueticule index [-pkg name] [-cuepkg name] [-o file] <dir>
  cueticule query [-pkg name] [-f termfile] <dir|file> [term]

Run "cueticule <command> -h" for the options of a command.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	switch os.Args[1] {
	case "index":
		runIndex(os.Args[2:])
	case "query":
		os.Exit(runQuery(os.Args[2:]))
	case "-h", "-help", "--help", "help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "cueticule: unknown command %q\n\n%s", os.Args[1], usage)
		os.Exit(2)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "cueticule:", err)
	os.Exit(1)
}
