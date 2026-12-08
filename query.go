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
	"cuelang.org/go/cue/parser"
	"cuelang.org/go/cue/token"
)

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

// isKBPath tells whether arg names a folder or a .cue file, rather than a
// term: "query ./kb" lacks its term.
func isKBPath(arg string) bool {
	fi, err := os.Stat(arg)
	return err == nil && (fi.IsDir() || strings.HasSuffix(arg, ".cue"))
}

// query unifies the term src with the KB at root. It returns the projected
// result, the exit code (0 ok, 1 conflict or broken KB, 2 bad term), and an
// error message for stderr. in names the instance to query; see across.
func query(root string, o kbOpts, in, src string) (out string, code int, msg string) {
	return across(root, o, in, src, false, queryOne)
}

// queryOne queries the value kb of one instance.
func queryOne(ctx *cue.Context, kb cue.Value, src string) (out string, code int, msg string) {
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
	if hollow(res) {
		return "", 0, "cueticule: no field of the KB matches the term\n"
	}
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

// answer is the result of a query on one instance.
type answer struct {
	name     string
	out, msg string
	code     int
}

// across runs one on the instances of the KB that in names: one instance,
// or "all". If in is empty, it runs on the instances that have a top-level
// field of the term, or on the only instance. The answers that agree are
// printed once; else each has a header that names its instances.
//
// The exit code is 2 if the term is not valid in an instance. Else, with
// anyOK (select mode), it is 0 if one instance matches; without it, it is 0
// if all agree with the term.
func across(root string, o kbOpts, in, src string, anyOK bool,
	one func(ctx *cue.Context, kb cue.Value, src string) (string, int, string)) (string, int, string) {
	kf, err := loadKB(root, o)
	if err != nil {
		return "", 1, "cueticule: " + err.Error() + "\n"
	}
	if len(kf.parseErrs) > 0 {
		return "", 1, "cueticule: the KB does not parse:\n" + strings.Join(kf.parseErrs, "\n") + "\n"
	}
	if len(kf.tagErrs) > 0 {
		return "", 1, "cueticule: " + strings.Join(kf.tagErrs, "\n") + "\n"
	}
	ctx := cuecontext.New()
	var chosen []*instance
	switch {
	case in == "all":
		chosen = kf.instances
	case in != "":
		i := kf.find(in)
		if i == nil {
			return "", 1, fmt.Sprintf("cueticule: no instance %q; the instances are %s\n", in, list(kf.names()))
		}
		chosen = []*instance{i}
	case len(kf.instances) == 1:
		chosen = kf.instances
	}

	values := map[*instance]cue.Value{}
	var answers []answer
	evalIn := func(i *instance) (cue.Value, bool) {
		if v, ok := values[i]; ok {
			return v, true
		}
		v, err := i.eval(ctx)
		if err != nil {
			answers = append(answers, answer{name: i.name, code: 1,
				msg: "cueticule: the KB itself does not evaluate:\n" + errors.Details(err, nil)})
			return v, false
		}
		values[i] = v
		return v, true
	}
	if chosen == nil {
		paths := termPaths(src)
		for _, i := range kf.instances {
			v, ok := evalIn(i)
			if ok && hasPath(v, paths) {
				chosen = append(chosen, i)
			}
		}
		if chosen == nil {
			chosen = kf.instances
		}
	}
	for _, i := range chosen {
		v, ok := evalIn(i)
		if !ok {
			continue
		}
		out, code, msg := one(ctx, v, src)
		answers = append(answers, answer{name: i.name, out: out, msg: msg, code: code})
	}
	out, code, msg := combine(answers, len(chosen) > 1, anyOK)
	return out, code, kf.relative(msg)
}

// combine merges the answers of the instances.
func combine(answers []answer, many, anyOK bool) (string, int, string) {
	if !many && len(answers) == 1 {
		a := answers[0]
		return a.out, a.code, a.msg
	}
	code, oks := 0, 0
	for _, a := range answers {
		switch {
		case a.code == 2:
			return "", 2, a.msg
		case a.code == 0:
			oks++
		default:
			code = 1
		}
	}
	if anyOK {
		code = 1
		if oks > 0 {
			code = 0
		}
	}
	// Group the answers with the same output, and the same message.
	var outs, msgs []string
	byOut, byMsg := map[string][]string{}, map[string][]string{}
	for _, a := range answers {
		if a.code == 0 && a.out != "" {
			if _, ok := byOut[a.out]; !ok {
				outs = append(outs, a.out)
			}
			byOut[a.out] = append(byOut[a.out], a.name)
			continue
		}
		if anyOK && oks > 0 && a.code == 1 {
			continue // an instance without a match
		}
		if a.code == 0 && hasOut(answers) {
			continue // no field matches here, but in another instance
		}
		if a.msg != "" {
			if _, ok := byMsg[a.msg]; !ok {
				msgs = append(msgs, a.msg)
			}
			byMsg[a.msg] = append(byMsg[a.msg], a.name)
		}
	}
	var msg strings.Builder
	for _, m := range msgs {
		word := "instance"
		if len(byMsg[m]) > 1 {
			word = "instances"
		}
		fmt.Fprintf(&msg, "%s %s: %s", word, strings.Join(byMsg[m], ", "), m)
	}
	var b strings.Builder
	if len(outs) == 1 && len(byOut[outs[0]]) == len(answers) {
		b.WriteString(outs[0]) // all instances agree
	} else {
		for i, o := range outs {
			if i > 0 {
				b.WriteString("\n")
			}
			fmt.Fprintf(&b, "// instance: %s\n%s", strings.Join(byOut[o], ", "), o)
		}
	}
	return b.String(), code, msg.String()
}

// hollow reports whether x is a struct with no field but empty structs:
// the projection of patterns that match nothing.
func hollow(x ast.Expr) bool {
	st, ok := x.(*ast.StructLit)
	if !ok {
		return false
	}
	for _, d := range st.Elts {
		f, ok := d.(*ast.Field)
		if !ok || !hollow(f.Value) {
			return false
		}
	}
	return true
}

func hasOut(answers []answer) bool {
	for _, a := range answers {
		if a.code == 0 && a.out != "" {
			return true
		}
	}
	return false
}

// termPaths returns the paths of the term, each up to its first pattern or
// leaf, or nil if the term does not parse.
func termPaths(src string) [][]cue.Selector {
	expr, err := parseTerm(src)
	if err != nil {
		return nil
	}
	var paths [][]cue.Selector
	var walk func(x ast.Expr, path []cue.Selector)
	walk = func(x ast.Expr, path []cue.Selector) {
		fields, ok := navigable(x)
		if !ok {
			paths = append(paths, path)
			return
		}
		for _, f := range fields {
			sel, err := selectorOf(f.Label)
			if err != nil {
				paths = append(paths, path) // a pattern
				continue
			}
			walk(f.Value, append(path[:len(path):len(path)], sel))
		}
	}
	walk(expr, nil)
	return paths
}

// hasPath reports whether kb has one of the paths in full. With no paths,
// it does.
func hasPath(kb cue.Value, paths [][]cue.Selector) bool {
	if paths == nil {
		return true
	}
	for _, p := range paths {
		ok := true
		for i, sel := range p {
			if !inKB(kb, cue.MakePath(p[:i]...), sel) {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// parseTerm parses a term as an expression, or as a file body: a: 1\nb: 2.
func parseTerm(src string) (ast.Expr, error) {
	expr, err := parser.ParseExpr("query", src)
	if err == nil {
		return expr, nil
	}
	f, ferr := parser.ParseFile("query", src)
	if ferr != nil {
		return nil, err
	}
	return &ast.StructLit{Elts: f.Decls}, nil
}

// ---------------------------------------------------------------------------
// Select mode

// selectQuery matches the term src against the KB at root, as a filter.
// The term is read as syntax, not unified with the whole KB:
//
//   - a field a: T moves to the field a of the KB, which must exist;
//   - a pattern [P]: T keeps the fields of the KB whose label matches P and
//     whose value matches T, and drops the others;
//   - any other expression is a leaf: the value of the KB must unify with
//     it. A definition such as #Stateless is checked as an open type: the
//     value can have more fields.
//
// An entry kept by a pattern must match all of its fields, and each of its
// own patterns must keep at least one field. The exit code is 0 if the term
// matches, 1 if not or if the KB is broken, and 2 if the term is not valid.
func selectQuery(root string, o kbOpts, in, src string) (out string, code int, msg string) {
	if _, err := parseTerm(src); err != nil {
		return "", 2, errors.Details(err, nil)
	}
	return across(root, o, in, src, true, selectOne)
}

// selectOne matches the term against the value kb of one instance.
func selectOne(ctx *cue.Context, kb cue.Value, src string) (out string, code int, msg string) {
	expr, err := parseTerm(src)
	if err != nil {
		return "", 2, errors.Details(err, nil)
	}
	s := &selector{kb: kb}
	res, ok := s.match(expr, kb, cue.Path{})
	if s.err != nil {
		return "", 2, errors.Details(s.err, nil)
	}
	if !ok {
		return "", 1, "cueticule: no part of the KB matches the term\n"
	}
	var node ast.Node = res
	if st, isStruct := res.(*ast.StructLit); isStruct {
		node = &ast.File{Decls: st.Elts}
	}
	b, err := format.Node(node, format.Simplify())
	if err != nil {
		return "", 1, "cueticule: " + err.Error() + "\n"
	}
	return string(b), 0, ""
}

type selector struct {
	kb  cue.Value
	err error // the first error in the term, such as an unknown reference
}

// match matches the term expression x against v, the value of the KB at
// path. It returns the projected result and whether v matches.
func (s *selector) match(x ast.Expr, v cue.Value, path cue.Path) (ast.Expr, bool) {
	fields, ok := navigable(x)
	if !ok {
		return s.leaf(x, v)
	}
	var elts []any
	for _, f := range fields {
		if l, isPattern := f.Label.(*ast.ListLit); isPattern {
			kept, ok := s.pattern(l, f.Value, v, path)
			if !ok {
				return nil, false
			}
			elts = append(elts, kept...)
			continue
		}
		sel, err := selectorOf(f.Label)
		if err != nil {
			s.fail(err)
			return nil, false
		}
		sub := v.LookupPath(cue.MakePath(sel))
		if !sub.Exists() {
			return nil, false
		}
		res, ok := s.match(f.Value, sub, cue.MakePath(append(path.Selectors(), sel)...))
		if !ok {
			return nil, false
		}
		elts = append(elts, newField(sel, res))
	}
	return ast.NewStruct(elts...), true
}

// pattern keeps the fields of v whose label matches l and whose value
// matches x. It reports false if no field is kept.
func (s *selector) pattern(l *ast.ListLit, x ast.Expr, v cue.Value, path cue.Path) ([]any, bool) {
	if len(l.Elts) != 1 {
		s.fail(fmt.Errorf("query: a pattern has one expression: [string]"))
		return nil, false
	}
	p := s.compile(l.Elts[0])
	if !p.Exists() {
		return nil, false
	}
	it, err := v.Fields()
	if err != nil {
		return nil, false
	}
	var kept []any
	for it.Next() {
		sel := it.Selector()
		if p.Unify(p.Context().Encode(sel.Unquoted())).Err() != nil {
			continue
		}
		if res, ok := s.match(x, it.Value(), cue.MakePath(append(path.Selectors(), sel)...)); ok {
			kept = append(kept, newField(sel, res))
		}
	}
	return kept, len(kept) > 0
}

// leaf checks that v unifies with the expression x, compiled in the scope
// of the KB. Closedness is not checked: x: #A matches a value that has all
// the fields of #A and more.
func (s *selector) leaf(x ast.Expr, v cue.Value) (ast.Expr, bool) {
	t := s.compile(x)
	if !t.Exists() {
		return nil, false
	}
	if !hasFields(t, v) {
		return nil, false
	}
	u := v.Unify(t)
	err := u.Validate()
	if err != nil && !onlyClosedness(err) {
		return nil, false
	}
	if err != nil {
		u = v // an open match: show the value of the KB
	}
	return toExpr(u.Syntax(cue.Final(), cue.Docs(false), cue.Definitions(true))), true
}

func (s *selector) compile(x ast.Expr) cue.Value {
	v := s.kb.Context().BuildExpr(x, cue.Scope(s.kb), cue.InferBuiltins(true))
	if err := v.Err(); err != nil {
		s.fail(err)
		return cue.Value{}
	}
	return v
}

func (s *selector) fail(err error) {
	if s.err == nil {
		s.err = err
	}
}

// navigable returns the fields of x if x is a struct of plain fields: those
// the selector moves through. Any other expression is a leaf.
func navigable(x ast.Expr) ([]*ast.Field, bool) {
	st, ok := x.(*ast.StructLit)
	if !ok || len(st.Elts) == 0 {
		return nil, false
	}
	var fields []*ast.Field
	for _, d := range st.Elts {
		f, ok := d.(*ast.Field)
		if !ok || f.Constraint != token.ILLEGAL {
			return nil, false
		}
		switch l := f.Label.(type) {
		case *ast.Ident, *ast.BasicLit:
		case *ast.ListLit:
			if len(l.Elts) == 1 {
				if _, alias := l.Elts[0].(*ast.Alias); alias {
					return nil, false
				}
			}
		default:
			return nil, false
		}
		fields = append(fields, f)
	}
	return fields, true
}

// selectorOf turns a field label of the term into a selector.
func selectorOf(l ast.Label) (cue.Selector, error) {
	switch l := l.(type) {
	case *ast.Ident:
		p := cue.ParsePath(l.Name)
		if err := p.Err(); err != nil {
			return cue.Selector{}, err
		}
		return p.Selectors()[0], nil
	case *ast.BasicLit:
		name, _, err := ast.LabelName(l)
		if err != nil {
			return cue.Selector{}, err
		}
		return cue.Str(name), nil
	}
	return cue.Selector{}, fmt.Errorf("query: unsupported label")
}

func newField(sel cue.Selector, x ast.Expr) *ast.Field {
	f := &ast.Field{Label: label(sel), Value: x}
	ast.SetRelPos(f, token.Newline)
	return f
}

// hasFields reports whether v has every regular field of t, at any depth.
// Unification alone would add the missing ones: web: #Stateful would
// succeed and add volume: string.
func hasFields(t, v cue.Value) bool {
	it, err := t.Fields()
	if err != nil {
		return true
	}
	for it.Next() {
		sub := v.LookupPath(cue.MakePath(it.Selector()))
		if !sub.Exists() || !hasFields(it.Value(), sub) {
			return false
		}
	}
	return true
}

// onlyClosedness reports whether all errors are fields that a closed struct
// does not allow.
func onlyClosedness(err error) bool {
	for _, e := range errors.Errors(err) {
		format, _ := e.Msg()
		if !strings.Contains(format, "not allowed") {
			return false
		}
	}
	return true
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
		text := "// not in KB"
		if byPattern(kb, path, sel) {
			text = "// not in KB; a pattern of the KB allows it"
		}
		ast.AddComment(f, &ast.CommentGroup{Line: true, Position: 4,
			List: []*ast.Comment{{Text: text}}})
	}
	return f
}

// byPattern reports whether a pattern of the KB at path, such as
// [Name=string]: {...}, matches the label sel.
func byPattern(kb cue.Value, path cue.Path, sel cue.Selector) bool {
	if sel.LabelType() != cue.StringLabel {
		return false
	}
	it, err := kb.LookupPath(path).Fields(cue.Patterns(true))
	if err != nil {
		return false
	}
	for it.Next() {
		ps := it.Selector()
		if ps.ConstraintType() != cue.PatternConstraint {
			continue
		}
		p := ps.Pattern()
		if p.Unify(p.Context().Encode(sel.Unquoted())).Err() == nil {
			return true
		}
	}
	return false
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
