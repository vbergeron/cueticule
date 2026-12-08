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
//
// This file holds the command line: the subcommands, their flags and their
// arguments. Each subcommand lives in its own file (index.go and syntax.go,
// query.go, guide.go), and common.go loads the KB for them.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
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

func main() { os.Exit(run(os.Args[1:])) }

// run dispatches the arguments to a subcommand and returns the exit code.
func run(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
	switch args[0] {
	case "index":
		return runIndex(args[1:])
	case "query":
		return runQuery(args[1:])
	case "guide":
		return runGuide(args[1:])
	case "-h", "-help", "--help", "help":
		fmt.Print(usage)
		return 0
	default:
		fmt.Fprintf(os.Stderr, "cueticule: unknown command %q\n\n%s", args[0], usage)
		return 2
	}
}

// runGuide, runIndex and runQuery parse the arguments of a subcommand, run
// it and return the exit code.

func runGuide(args []string) int {
	if len(args) > 0 {
		fmt.Fprintln(os.Stderr, "usage: cueticule guide")
		return 2
	}
	fmt.Print(guide)
	return 0
}

func runIndex(args []string) int {
	fs := flag.NewFlagSet("index", flag.ExitOnError)
	pkg := fs.String("pkg", "", "package to index (default: the package with files at the top of the folder, or the only package found)")
	out := fs.String("o", "", "output file (default: stdout)")
	cuePkg := fs.String("cuepkg", "kbindex", "package name of the generated CUE file")
	depth := fs.Int("depth", 0, "only list paths up to this many labels (default: 0, no limit)")
	merge := fs.Bool("merge", false, mergeUsage)
	var tags tagFlags
	fs.Var(&tags, "t", tagUsage)
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: cueticule index [-pkg name] [-t tag]... [-merge] [-cuepkg name] [-depth n] [-o file] [dir|file]\n\nThe KB is the current folder by default.\n\n")
		fs.PrintDefaults()
	}
	fs.Parse(args)
	root := "."
	switch fs.NArg() {
	case 0:
	case 1:
		root = fs.Arg(0)
	default:
		fs.Usage()
		return 2
	}

	kf, err := loadKB(root, kbOpts{pkg: *pkg, tags: tags, merge: *merge})
	if err != nil {
		return fail(err)
	}
	for _, e := range kf.parseErrs {
		fmt.Fprintln(os.Stderr, "warning:", e)
	}
	ix := buildIndex(kf, *depth)
	if len(ix.errors) > 0 {
		fmt.Fprintln(os.Stderr, "warning: the KB does not evaluate; the index holds declarations only")
	}
	text := ix.cue(*cuePkg)

	if *out == "" {
		fmt.Print(text)
		return 0
	}
	if err := writeFile(*out, text); err != nil {
		return fail(err)
	}
	return 0
}

func runQuery(args []string) int {
	fs := flag.NewFlagSet("query", flag.ExitOnError)
	pkg := fs.String("pkg", "", "package to query (default: the package with files at the top of the folder, or the only package found)")
	termFile := fs.String("f", "", "read the term from this file (- for stdin) instead of the command line (default: the term argument)")
	sel := fs.Bool("select", false, "filter: keep the fields that match a [pattern] of the term, and check types without closedness (default: false, unify the term with the KB)")
	in := fs.String("in", "", "query this instance (a folder of the KB, as in the index), or all of them with all (default: the instances that have the paths of the term, else all)")
	merge := fs.Bool("merge", false, mergeUsage)
	var tags tagFlags
	fs.Var(&tags, "t", tagUsage)
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: cueticule query [-select] [-in instance] [-pkg name] [-t tag]... [-merge] [-f termfile] [dir|file] [term]\n\nThe KB is the current folder by default: with one argument, it is the term,\nor the KB with -f.\n\n")
		fs.PrintDefaults()
	}
	fs.Parse(args)

	// The KB defaults to the current folder: the term is the last argument,
	// unless -f gives it.
	root := "."
	var src string
	switch {
	case *termFile != "" && fs.NArg() <= 1:
		if fs.NArg() == 1 {
			root = fs.Arg(0)
		}
		var b []byte
		var err error
		if *termFile == "-" {
			b, err = io.ReadAll(os.Stdin)
		} else {
			b, err = os.ReadFile(*termFile)
		}
		if err != nil {
			return fail(err)
		}
		src = string(b)
	case *termFile == "" && fs.NArg() == 1:
		if isKBPath(fs.Arg(0)) {
			fmt.Fprintf(os.Stderr, "cueticule: missing term after %s\n", fs.Arg(0))
			fs.Usage()
			return 2
		}
		src = fs.Arg(0)
	case *termFile == "" && fs.NArg() == 2:
		root, src = fs.Arg(0), fs.Arg(1)
	default:
		fs.Usage()
		return 2
	}

	run := query
	if *sel {
		run = selectQuery
	}
	out, code, msg := run(root, kbOpts{pkg: *pkg, tags: tags, merge: *merge}, *in, src)
	fmt.Fprint(os.Stderr, msg)
	fmt.Print(out)
	return code
}

// writeFile writes text to name next to it, then renames, so a failure
// never leaves a truncated file behind.
func writeFile(name, text string) error {
	tmp, err := os.CreateTemp(filepath.Dir(name), ".cueticule-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(text); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), name)
}

// isKBPath tells whether arg names a folder or a .cue file, rather than a
// term: "query ./kb" lacks its term.
func isKBPath(arg string) bool {
	fi, err := os.Stat(arg)
	return err == nil && (fi.IsDir() || strings.HasSuffix(arg, ".cue"))
}

// ---------------------------------------------------------------------------
// Flags and errors shared by the subcommands

// tagFlags collects the repeated -t flag.
type tagFlags []string

func (t *tagFlags) String() string     { return strings.Join(*t, ",") }
func (t *tagFlags) Set(s string) error { *t = append(*t, s); return nil }

const mergeUsage = "evaluate all the files under the folder as one instance (default: false, one instance per folder, as CUE does)"

const tagUsage = "build tag for @if and @tag attributes, as in name or name=value (repeatable; default: none)"

// fail prints err and returns the exit code of a failure.
func fail(err error) int {
	fmt.Fprintln(os.Stderr, "cueticule:", err)
	return 1
}
