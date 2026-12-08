// cueticule makes an agent aware of how a CUE knowledge base (KB) is
// organized and typed, so it can run meaningful queries and greps.
//
// Usage:
//
//	cueticule index [-pkg name] [-t tag]... [-merge] [-cuepkg name] [-depth n] [-o file] [dir|file]
//	cueticule query [-select] [-in instance] [-pkg name] [-t tag]... [-merge] [-f termfile] [dir|file] [term]
//	cueticule guide
//
// index writes an index of the KB: its definitions (the types and their
// taxonomy) and every path with its kind, value and declaration sites, one
// per line. The index is CUE with its own schema.
// query unifies a CUE term with the whole KB and prints the result,
// projected onto the shape of the term. With -select, the patterns of the
// term filter the KB instead. It works on the index as well.
// guide prints the instructions for agents (skill/SKILL.md).
package main

import (
	"fmt"
	"os"
)

const usage = `cueticule — make an agent aware of how a CUE knowledge base is organized and typed

usage:
  cueticule index [-pkg name] [-t tag]... [-merge] [-cuepkg name] [-depth n] [-o file] [dir|file]
  cueticule query [-select] [-in instance] [-pkg name] [-t tag]... [-merge] [-f termfile] [dir|file] [term]
  cueticule guide

index  writes a one-line-per-path index of the KB, in CUE
query  unifies a CUE term with the KB (or with its index) and prints the answer
guide  prints the instructions for agents (an agent skill)

The KB (dir|file) is the current folder by default.
Run "cueticule <command> -h" for the options of a command.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	switch os.Args[1] {
	case "index":
		os.Exit(runIndex(os.Args[2:]))
	case "query":
		os.Exit(runQuery(os.Args[2:]))
	case "guide":
		os.Exit(runGuide(os.Args[2:]))
	case "-h", "-help", "--help", "help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "cueticule: unknown command %q\n\n%s", os.Args[1], usage)
		os.Exit(2)
	}
}
