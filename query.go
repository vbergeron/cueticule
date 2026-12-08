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
	"io"
	"os"
	"strings"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/cue/token"
)

func runQuery(args []string) int {
	fs := flag.NewFlagSet("query", flag.ExitOnError)
	pkg := fs.String("pkg", "", "package to query (default: the only package found)")
	termFile := fs.String("f", "", "read the term from this file (- for stdin) instead of the command line")
	var tags tagFlags
	fs.Var(&tags, "t", tagUsage)
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: cueticule query [-pkg name] [-t tag]... [-f termfile] <dir|file> [term]\n")
		fs.PrintDefaults()
	}
	fs.Parse(args)

	var src string
	switch {
	case *termFile != "" && fs.NArg() == 1:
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
	case *termFile == "" && fs.NArg() == 2:
		src = fs.Arg(1)
	default:
		fs.Usage()
		return 2
	}

	out, code, msg := query(fs.Arg(0), *pkg, tags, src)
	fmt.Fprint(os.Stderr, msg)
	fmt.Print(out)
	return code
}

// query unifies the term src with the KB at root. It returns the projected
// result, the exit code (0 ok, 1 conflict or broken KB, 2 bad term), and an
// error message for stderr.
func query(root, pkg string, tags []string, src string) (out string, code int, msg string) {
	kf, err := loadKB(root, pkg, tags)
	if err != nil {
		return "", 1, "cueticule: " + err.Error() + "\n"
	}
	if len(kf.parseErrs) > 0 {
		return "", 1, "cueticule: the KB does not parse:\n" + strings.Join(kf.parseErrs, "\n") + "\n"
	}
	ctx := cuecontext.New()
	kb, err := kf.eval(ctx)
	if err != nil {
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
	if strings.TrimSpace(string(b)) == "" {
		return "", 0, "cueticule: no field of the KB matches the term\n"
	}
	return string(b), 0, ""
}

// pattern is a pattern constraint of the term: [label]: value.
type pattern struct{ label, value cue.Value }

// project renders u restricted to the shape of term t. kb is used to tell
// which paths come from the term alone.
func project(kb, t, u cue.Value, path cue.Path) ast.Expr {
	fields, _ := t.Fields(cue.Definitions(true), cue.Optional(true), cue.Patterns(true))

	var elts []any
	var patterns []pattern
	seen := map[string]bool{}
	for fields.Next() {
		sel := fields.Selector()
		if sel.ConstraintType() == cue.PatternConstraint {
			patterns = append(patterns, pattern{sel.Pattern(), fields.Value()})
			continue
		}
		seen[sel.String()] = true
		elts = append(elts, field(kb, fields.Value(), u.LookupPath(cue.MakePath(sel)), path, sel))
	}
	if len(patterns) > 0 {
		// [pattern]: apply the shape of every matching pattern to the
		// fields of the result. Like in CUE, patterns match regular fields
		// only.
		it, _ := u.Fields()
		for it.Next() {
			sel := it.Selector()
			if seen[sel.String()] {
				continue
			}
			var shape cue.Value
			for _, p := range patterns {
				if p.label.Unify(t.Context().Encode(sel.Unquoted())).Err() != nil {
					continue
				}
				if shape.Exists() {
					shape = shape.Unify(p.value)
				} else {
					shape = p.value
				}
			}
			sub := cue.MakePath(append(path.Selectors(), sel)...)
			if shape.Exists() && hasAny(kb, shape, sub) {
				elts = append(elts, field(kb, shape, it.Value(), path, sel))
			}
		}
		if len(elts) == 0 {
			return ast.NewStruct() // no field matches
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

// hasAny reports whether the KB has, at path, at least one of the fields the
// term t asks for. A pattern of the term skips the fields that have none:
// paths: [string]: is: _ lists the entries that have an is, and does not
// show an empty one for the others.
func hasAny(kb, t cue.Value, path cue.Path) bool {
	it, err := t.Fields(cue.Definitions(true), cue.Optional(true), cue.Patterns(true))
	if err != nil {
		return true // t is not a struct: a leaf asks for the value itself
	}
	asked := false
	for it.Next() {
		sel := it.Selector()
		if sel.ConstraintType() == cue.PatternConstraint {
			return true
		}
		asked = true
		if kb.LookupPath(cue.MakePath(append(path.Selectors(), sel)...)).Exists() {
			return true
		}
	}
	return !asked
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

// dataLabel turns a KB label into a regular (non-definition, non-hidden)
// field label, quoting it whenever a bare identifier would change its
// meaning.
func dataLabel(name string) ast.Label {
	if ast.IsValidIdent(name) && !strings.HasPrefix(name, "#") &&
		!strings.HasPrefix(name, "_") && !reserved[name] {
		return ast.NewIdent(name)
	}
	return ast.NewString(name)
}

var reserved = map[string]bool{
	"true": true, "false": true, "null": true, "for": true, "in": true,
	"if": true, "let": true, "import": true, "package": true,
	"div": true, "mod": true, "quo": true, "rem": true,
}
