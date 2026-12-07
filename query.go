// The query subcommand unifies a CUE term with the whole KB.
//
// The term is ordinary CUE. Unification does the work:
//
//   - a conflict means the term is incompatible with the KB: the errors are
//     printed with the KB locations that cause them, and the exit code is 1;
//   - otherwise the unified value is printed, restricted to the paths that
//     the term mentions. A leaf of the term decides how much is shown:
//     "_" shows the whole subtree, a constraint shows the value it meets.
//
// [string] in the term matches every field at that level, so
// `services: [string]: replicas: _` lists the replicas of every service.
//
// The term is compiled in the scope of the KB, so it can use its definitions:
// `services: pay: web: #Stateful` asks whether web is a #Stateful.
//
// Paths of the term that the KB does not define are marked "// not in KB".
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/build"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/cue/token"
)

func runQuery(args []string) int {
	fs := flag.NewFlagSet("query", flag.ExitOnError)
	pkg := fs.String("pkg", "", "package to query (default: the only package found)")
	termFile := fs.String("f", "", "read the term from this file instead of the command line")
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: cueticule query [-pkg name] [-f termfile] <dir|file> [term]\n")
		fs.PrintDefaults()
	}
	fs.Parse(args)

	var src string
	switch {
	case *termFile != "" && fs.NArg() == 1:
		b, err := os.ReadFile(*termFile)
		if err != nil {
			fatal(err)
		}
		src = string(b)
	case *termFile == "" && fs.NArg() == 2:
		src = fs.Arg(1)
	default:
		fs.Usage()
		return 2
	}

	out, code, msg := query(fs.Arg(0), *pkg, src)
	fmt.Fprint(os.Stderr, msg)
	fmt.Print(out)
	return code
}

// query unifies the term src with the KB at root. It returns the projected
// result, the exit code (0 ok, 1 conflict or broken KB, 2 bad term), and an
// error message for stderr.
func query(root, pkg, src string) (out string, code int, msg string) {
	ctx := cuecontext.New()
	kb, err := buildKB(ctx, root, pkg)
	if err != nil {
		return "", 1, "cueticule: " + err.Error() + "\n"
	}
	if err := kb.Err(); err != nil {
		return "", 1, "cueticule: the KB itself does not evaluate:\n" + errors.Details(err, nil)
	}

	// The term is compiled in the scope of the KB, so it can use the KB's
	// definitions: "services: pay: web: #Stateful" asks whether web is one.
	term := ctx.CompileString(src, cue.Filename("query"), cue.Scope(kb))
	if err := term.Err(); err != nil {
		return "", 2, errors.Details(err, nil)
	}

	u := kb.Unify(term)
	if err := u.Validate(); err != nil {
		return "", 1, errors.Details(err, nil)
	}

	res := project(kb, term, u, cue.Path{})
	var node ast.Node = res
	if s, ok := res.(*ast.StructLit); ok {
		node = &ast.File{Decls: s.Elts} // print top-level fields without braces
	}
	b, err := format.Node(node, format.Simplify())
	if err != nil {
		return "", 1, "cueticule: " + err.Error() + "\n"
	}
	return string(b), 0, ""
}

// buildKB evaluates the KB package (or a single file) without CUE's module
// loader: the files are parsed by load and added to one build instance.
func buildKB(ctx *cue.Context, root, pkg string) (cue.Value, error) {
	_, pfiles, err := load(root, pkg)
	if err != nil {
		return cue.Value{}, err
	}
	inst := build.NewContext().NewInstance(root, nil)
	for _, p := range pfiles {
		if err := inst.AddSyntax(p.f); err != nil {
			return cue.Value{}, err
		}
	}
	return ctx.BuildInstance(inst), nil
}

// project renders u restricted to the shape of term t. kb is used to tell
// which paths come from the term alone.
func project(kb, t, u cue.Value, path cue.Path) ast.Expr {
	pattern := t.LookupPath(cue.MakePath(cue.AnyString))
	fields, _ := t.Fields(cue.Definitions(true), cue.Optional(true))

	var elts []any
	seen := map[string]bool{}
	for fields.Next() {
		sel := fields.Selector()
		seen[sel.String()] = true
		elts = append(elts, field(kb, fields.Value(), u.LookupPath(cue.MakePath(sel)), path, sel))
	}
	if pattern.Exists() {
		// [string]: apply the pattern's shape to every field of the result.
		it, _ := u.Fields()
		for it.Next() {
			sel := it.Selector()
			if !seen[sel.String()] {
				elts = append(elts, field(kb, pattern, it.Value(), path, sel))
			}
		}
	}
	if len(elts) == 0 {
		// A leaf of the term: show the unified value at this path.
		// Final: the effective value — defaults selected, definitions
		// expanded, comprehensions evaluated.
		return toExpr(u.Syntax(cue.Final(), cue.Docs(false), cue.Definitions(true)))
	}
	return ast.NewStruct(elts...)
}

// toExpr turns the result of Value.Syntax into an expression: it is a File
// when the value needs imports, in which case its declarations form a struct.
func toExpr(n ast.Node) ast.Expr {
	switch n := n.(type) {
	case ast.Expr:
		return n
	case *ast.File:
		s := &ast.StructLit{}
		for _, d := range n.Decls {
			switch d.(type) {
			case *ast.Package, *ast.ImportDecl:
			default:
				s.Elts = append(s.Elts, d)
			}
		}
		return s
	}
	return ast.NewIdent("_")
}

func field(kb, t, u cue.Value, path cue.Path, sel cue.Selector) *ast.Field {
	sub := cue.MakePath(append(path.Selectors(), sel)...)
	f := &ast.Field{Label: label(sel), Value: project(kb, t, u, sub)}
	ast.SetRelPos(f, token.Newline)
	if !inKB(kb, path, sel) {
		ast.AddComment(f, &ast.CommentGroup{Line: true, Position: 4,
			List: []*ast.Comment{{Text: "// not in KB"}}})
	}
	return f
}

// inKB reports whether the KB declares sel under path, including optional
// fields (team?: ...), which LookupPath does not report as existing.
func inKB(kb cue.Value, path cue.Path, sel cue.Selector) bool {
	if kb.LookupPath(cue.MakePath(append(path.Selectors(), sel)...)).Exists() {
		return true
	}
	it, err := kb.LookupPath(path).Fields(cue.Optional(true), cue.Definitions(true))
	if err != nil {
		return false
	}
	for it.Next() {
		if labelName(it.Selector()) == labelName(sel) {
			return true
		}
	}
	return false
}

func labelName(sel cue.Selector) string {
	if sel.LabelType() == cue.StringLabel {
		return sel.Unquoted()
	}
	return strings.TrimSuffix(sel.String(), "?")
}

func label(sel cue.Selector) ast.Label {
	if sel.LabelType() == cue.StringLabel {
		return dataLabel(sel.Unquoted())
	}
	return ast.NewIdent(sel.String())
}
