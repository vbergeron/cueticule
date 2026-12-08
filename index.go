// The index subcommand writes an index of the KB for an agent, as CUE.
//
// The index has one line per path, so it can be read top to bottom, grepped,
// and queried with "cueticule query". It merges two passes:
//
//   - syntax (the second part of this file): where each path is declared,
//     and which definitions each declaration is unified with. It always
//     works, even on files that do not evaluate;
//   - evaluation: the effective kind and value of each path, including the
//     fields that definitions, patterns and comprehensions add.
//
// If the KB does not evaluate, the index holds the syntax pass and the errors.
package main

import (
	_ "embed"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/cue/literal"
	"cuelang.org/go/cue/token"
)

//go:embed schema.cue
var schema string

func runIndex(args []string) int {
	fs := flag.NewFlagSet("index", flag.ExitOnError)
	pkg := fs.String("pkg", "", "package to index (default: the only package found)")
	out := fs.String("o", "", "output file (default: stdout)")
	cuePkg := fs.String("cuepkg", "kbindex", "package name of the generated CUE file")
	depth := fs.Int("depth", 0, "only list paths up to this many labels (0: no limit)")
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: cueticule index [-pkg name] [-cuepkg name] [-depth n] [-o file] <dir|file>\n")
		fs.PrintDefaults()
	}
	fs.Parse(args)
	if fs.NArg() != 1 {
		fs.Usage()
		return 2
	}

	kf, err := load(fs.Arg(0), *pkg)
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
	// Write next to the target, then rename, so a failure never leaves a
	// truncated index behind.
	tmp, err := os.CreateTemp(filepath.Dir(*out), ".cueticule-*")
	if err != nil {
		return fail(err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(text); err != nil {
		tmp.Close()
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		return fail(err)
	}
	if err := os.Rename(tmp.Name(), *out); err != nil {
		return fail(err)
	}
	return 0
}

// entry is one line of paths.
type entry struct {
	segs     []string
	kind     string // evaluated kind, or the syntactic one if not evaluated
	value    string // final value as CUE, when concrete and short
	typ      string // constraint, when it says more than value
	is       []string
	via      string
	optional bool
	required bool
	guard    []string
	at       []site
}

// def is one line of defs.
type def struct {
	name       string
	at         []string
	embeds     []string
	embeddedBy []string
	fields     [][2]string // relative path, type
	instances  []string
}

type index struct {
	pkg     string
	files   []string
	byFile  map[string][]string
	imports map[string][]string
	impOrd  []string
	errors  []string

	defs     map[string]*def
	defOrder []string
	entries  map[string]*entry
	tree     *trie
	maxDepth int // paths deeper than this are not written (0: no limit)
}

func buildIndex(kf *kbFiles, maxDepth int) *index {
	ix := &index{
		pkg:     kf.pkg,
		byFile:  map[string][]string{},
		defs:    map[string]*def{},
		entries: map[string]*entry{},
		tree:    &trie{},
	}
	ix.errors = append(ix.errors, kf.parseErrs...)

	sx := newSyntaxIndex()
	for _, p := range kf.files {
		ix.files = append(ix.files, p.rel)
		sx.file(p.rel, p.f)
	}
	ix.imports, ix.impOrd = sx.imports, sx.impOrd

	if len(kf.parseErrs) == 0 {
		v, err := kf.eval(cuecontext.New())
		if err != nil {
			ix.errors = append(ix.errors, errorLines(err, kf)...)
		} else {
			ev := &evaluator{ix: ix}
			ev.walk(v, nil)
		}
	}
	ix.merge(sx)
	ix.maxDepth = maxDepth
	return ix
}

// errorLines renders each error on one line, with KB-relative positions.
func errorLines(err error, kf *kbFiles) []string {
	base := kf.root
	if fi, e := os.Stat(base); e == nil && !fi.IsDir() {
		base = filepath.Dir(base)
	}
	var out []string
	for _, e := range errors.Errors(err) {
		msg := e.Error()
		var locs []string
		for _, p := range errors.Positions(e) {
			name, _ := filepath.Rel(base, p.Filename())
			locs = append(locs, fmt.Sprintf("%s:%d", filepath.ToSlash(name), p.Line()))
		}
		if len(locs) > 0 {
			msg += " (" + strings.Join(locs, ", ") + ")"
		}
		out = append(out, msg)
	}
	return out
}

// ---------------------------------------------------------------------------
// Evaluation pass

type evaluator struct {
	ix *index
}

func (ev *evaluator) walk(v cue.Value, segs []string) {
	it, err := v.Fields(cue.Optional(true), cue.Definitions(true), cue.Hidden(true), cue.Patterns(true))
	if err != nil {
		return
	}
	for it.Next() {
		sel := it.Selector()
		sub := extend(segs, selSeg(sel))
		fv := it.Value()
		if len(segs) == 0 && sel.LabelType().IsDefinition() {
			ev.def(sub[0], fv)
			continue
		}
		e := ev.ix.entry(sub)
		describe(e, fv)
		switch sel.ConstraintType() {
		case cue.OptionalConstraint:
			e.optional = true
		case cue.RequiredConstraint:
			e.required = true
		}
		if fv.IncompleteKind() == cue.StructKind {
			ev.walk(fv, sub)
		}
	}
}

// describe sets the kind, value and type of e from the evaluated value v.
func describe(e *entry, v cue.Value) {
	k := v.IncompleteKind()
	e.kind = k.String()
	if k == cue.StructKind {
		return
	}
	val := v
	d, hasDefault := v.Default()
	if hasDefault {
		val = d
	}
	if val.IsConcrete() {
		if s := exprString(val.Syntax(cue.Final())); s != "" && !strings.Contains(s, "\n") && len(s) <= maxSummary {
			e.value = s
		}
	}
	if !v.IsConcrete() || hasDefault {
		if t := oneLine(v.Syntax()); t != e.value {
			e.typ = t
		}
	}
}

// def records a top-level definition with its expanded fields.
func (ev *evaluator) def(name string, v cue.Value) {
	d := ev.ix.def(name)
	var walk func(v cue.Value, prefix []string)
	walk = func(v cue.Value, prefix []string) {
		it, err := v.Fields(cue.Optional(true), cue.Patterns(true))
		if err != nil {
			return
		}
		for it.Next() {
			sel := it.Selector()
			seg := selSeg(sel)
			if sel.ConstraintType() == cue.OptionalConstraint {
				seg += "?"
			}
			rel := extend(prefix, seg)
			fv := it.Value()
			if fv.IncompleteKind() == cue.StructKind && len(rel) < 3 {
				walk(fv, rel)
				continue
			}
			t := "{…}"
			if fv.IncompleteKind() != cue.StructKind {
				t = oneLine(fv.Syntax())
			}
			d.fields = append(d.fields, [2]string{key(rel), t})
		}
	}
	walk(v, nil)
}

// selSeg writes a selector as a path segment: like Selector.String, without
// the ? or ! of optional and required fields.
func selSeg(sel cue.Selector) string {
	if sel.ConstraintType() == cue.PatternConstraint {
		return sel.String()
	}
	if sel.LabelType() == cue.StringLabel {
		return cue.Str(sel.Unquoted()).String()
	}
	return strings.TrimRight(sel.String(), "?!")
}

func exprString(n ast.Node) string {
	b, err := format.Node(n)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// oneLine renders a value as a short one-line summary, eliding structs.
func oneLine(n ast.Node) string {
	switch n := n.(type) {
	case ast.Expr:
		return summarize(n)
	case *ast.File:
		// A value that needs imports comes back as a file.
		for _, d := range n.Decls {
			if em, ok := d.(*ast.EmbedDecl); ok {
				return summarize(em.Expr)
			}
		}
		return "{…}"
	}
	return "_"
}

// ---------------------------------------------------------------------------
// Merge

func (ix *index) entry(segs []string) *entry {
	k := key(segs)
	e, ok := ix.entries[k]
	if !ok {
		e = &entry{segs: segs}
		ix.entries[k] = e
		ix.tree.insert(segs)
	}
	return e
}

func (ix *index) def(name string) *def {
	d, ok := ix.defs[name]
	if !ok {
		d = &def{name: name}
		ix.defs[name] = d
		ix.defOrder = append(ix.defOrder, name)
	}
	return d
}

func (ix *index) merge(sx *syntaxIndex) {
	// List definitions in source order; evaluation order differs.
	evalOrder := ix.defOrder
	ix.defOrder = nil
	for _, k := range sx.order {
		if dc := sx.decls[k]; len(dc.segs) == 1 && isDef(k) {
			ix.def(k)
		}
	}
	for _, name := range evalOrder {
		if !contains(ix.defOrder, name) {
			ix.defOrder = append(ix.defOrder, name)
		}
	}

	for _, k := range sx.order {
		dc := sx.decls[k]
		segs := dc.segs
		file := func(s site) string { return s.loc[:strings.LastIndex(s.loc, ":")] }

		if isDef(segs[0]) {
			if len(segs) == 1 {
				d := ix.def(segs[0])
				for _, s := range dc.sites {
					d.at = append(d.at, s.loc)
					ix.addFile(file(s), segs[0])
				}
				d.embeds = dc.is
			}
			continue // fields of definitions are listed in defs
		}
		e := ix.entry(segs)
		if e.kind == "" && dc.kind != sField {
			e.kind = dc.kind
		}
		e.at = append(e.at, dc.sites...)
		e.is = dc.is
		e.optional = e.optional || dc.optional
		e.required = e.required || dc.required
		e.guard = dc.conditions
		top := segs
		if len(top) > 2 {
			top = top[:2]
		}
		for _, s := range dc.sites {
			ix.addFile(file(s), key(top))
		}
	}

	// via: where a path with no declaration of its own comes from.
	var generators []*entry
	for _, e := range ix.entries {
		if len(e.at) > 0 && hasWildcard(e.segs) {
			generators = append(generators, e)
		}
	}
	for k, e := range ix.entries {
		if len(e.at) > 0 {
			continue
		}
		if hasWildcard(e.segs) {
			// A pattern that evaluation copied from a parent pattern onto
			// one of its instances: the parent pattern already says it.
			delete(ix.entries, k)
			continue
		}
		for _, g := range generators {
			if matches(g.segs, e.segs) {
				e.via = key(g.segs)
				break
			}
		}
		if e.via == "" {
			e.via = ix.viaDef(e.segs, sx)
		}
	}

	// Reverse edges of the taxonomy.
	for _, name := range ix.defOrder {
		for _, em := range ix.defs[name].embeds {
			if p, ok := ix.defs[em]; ok && !contains(p.embeddedBy, name) {
				p.embeddedBy = append(p.embeddedBy, name)
			}
		}
	}
	for _, k := range ix.keys(0) {
		e := ix.entries[k]
		if hasWildcard(e.segs) {
			continue
		}
		for _, name := range ix.ancestors(e.is) {
			ix.defs[name].instances = append(ix.defs[name].instances, k)
		}
	}
}

// keys lists the paths in tree order, up to depth labels (0: all).
func (ix *index) keys(depth int) []string {
	var out []string
	for _, k := range ix.tree.keys() {
		if e, ok := ix.entries[k]; ok && (depth == 0 || len(e.segs) <= depth) {
			out = append(out, k)
		}
	}
	return out
}

func (ix *index) addFile(file, k string) {
	if !contains(ix.byFile[file], k) {
		ix.byFile[file] = append(ix.byFile[file], k)
	}
}

// ancestors returns the definitions in names and all those they embed.
func (ix *index) ancestors(names []string) []string {
	var out []string
	var add func(n string)
	add = func(n string) {
		if _, ok := ix.defs[n]; !ok || contains(out, n) {
			return
		}
		out = append(out, n)
		for _, em := range ix.defs[n].embeds {
			add(em)
		}
	}
	for _, n := range names {
		add(n)
	}
	return out
}

// viaDef finds the definition field that declares segs: the nearest
// ancestor declared as a definition D, with D's field at the rest of the path.
func (ix *index) viaDef(segs []string, sx *syntaxIndex) string {
	for i := len(segs) - 1; i > 0; i-- {
		anc, ok := ix.entries[key(segs[:i])]
		if !ok {
			continue
		}
		for _, d := range ix.ancestors(anc.is) {
			k := key(append([]string{d}, segs[i:]...))
			if _, ok := sx.decls[k]; ok {
				return k
			}
		}
	}
	return ""
}

func hasWildcard(segs []string) bool {
	for _, s := range segs {
		if isWildcard(s) {
			return true
		}
	}
	return false
}

func isWildcard(s string) bool { return strings.HasPrefix(s, "[") || strings.HasPrefix(s, "(") }

// matches reports whether pattern path p covers path q: same length, and
// each segment equal or a wildcard ([pattern] or (dynamic label)).
func matches(p, q []string) bool {
	if len(p) != len(q) {
		return false
	}
	for i := range p {
		if p[i] != q[i] && !(isWildcard(p[i]) && !isDef(q[i])) {
			return false
		}
	}
	return true
}

// trie keeps paths in first-seen order, grouped under their parents.
type trie struct {
	order []string
	kids  map[string]*trie
	set   bool
}

func (t *trie) insert(segs []string) {
	n := t
	for _, s := range segs {
		if n.kids == nil {
			n.kids = map[string]*trie{}
		}
		c, ok := n.kids[s]
		if !ok {
			c = &trie{}
			n.kids[s] = c
			n.order = append(n.order, s)
		}
		n = c
	}
	n.set = true
}

func (t *trie) keys() []string {
	var out []string
	var walk func(n *trie, path []string)
	walk = func(n *trie, path []string) {
		if n.set {
			out = append(out, key(path))
		}
		for _, s := range n.order {
			walk(n.kids[s], extend(path, s))
		}
	}
	walk(t, nil)
	return out
}

// ---------------------------------------------------------------------------
// Output

func (ix *index) cue(cuePkg string) string {
	var b strings.Builder
	b.WriteString(strings.Replace(schema, "package kbindex", "package "+cuePkg, 1))
	b.WriteString("\n// ---------------------------------------------------------------------------\n")
	b.WriteString("// Data\n\n")

	fmt.Fprintf(&b, "pkg: %s\n", q(ix.pkg))
	b.WriteString("files: {\n")
	for _, f := range ix.files {
		fmt.Fprintf(&b, "\t%s: %s\n", q(f), list(ix.byFile[f]))
	}
	b.WriteString("}\n")
	if len(ix.impOrd) > 0 {
		b.WriteString("imports: {\n")
		for _, p := range ix.impOrd {
			fmt.Fprintf(&b, "\t%s: %s\n", q(p), list(ix.imports[p]))
		}
		b.WriteString("}\n")
	}
	if len(ix.errors) > 0 {
		b.WriteString("errors: [\n")
		for _, e := range ix.errors {
			fmt.Fprintf(&b, "\t%s,\n", q(e))
		}
		b.WriteString("]\n")
	}

	b.WriteString("defs: {\n")
	for _, name := range ix.defOrder {
		d := ix.defs[name]
		var parts []string
		if len(d.at) > 0 {
			parts = append(parts, "at: "+list(d.at))
		}
		if len(d.embeds) > 0 {
			parts = append(parts, "embeds: "+list(d.embeds))
		}
		if len(d.embeddedBy) > 0 {
			parts = append(parts, "embeddedBy: "+list(d.embeddedBy))
		}
		if len(d.fields) > 0 {
			var fs []string
			for _, f := range d.fields {
				fs = append(fs, q(f[0])+": "+q(f[1]))
			}
			parts = append(parts, "fields: {"+strings.Join(fs, ", ")+"}")
		}
		if len(d.instances) > 0 {
			parts = append(parts, "instances: "+list(d.instances))
		}
		fmt.Fprintf(&b, "\t%s: {%s}\n", q(name), strings.Join(parts, ", "))
	}
	b.WriteString("}\n")

	b.WriteString("paths: {\n")
	for _, k := range ix.keys(ix.maxDepth) {
		e := ix.entries[k]
		var parts []string
		if e.kind != "" {
			parts = append(parts, "kind: "+q(e.kind))
		}
		if e.value != "" {
			parts = append(parts, "value: "+e.value)
		}
		if e.typ != "" {
			parts = append(parts, "type: "+q(e.typ))
		}
		if len(e.is) > 0 {
			parts = append(parts, "is: "+list(e.is))
		}
		if e.via != "" {
			parts = append(parts, "via: "+q(e.via))
		}
		if e.optional {
			parts = append(parts, "optional: true")
		}
		if e.required {
			parts = append(parts, "required: true")
		}
		if len(e.guard) > 0 {
			parts = append(parts, "guard: "+list(e.guard))
		}
		if len(e.at) > 0 {
			var locs []string
			var exprs []string
			for _, s := range e.at {
				if i := indexOf(locs, s.loc); i >= 0 {
					exprs[i] += " & " + s.expr
					continue
				}
				locs = append(locs, s.loc)
				exprs = append(exprs, s.expr)
			}
			var as []string
			for i := range locs {
				as = append(as, q(locs[i])+": "+q(exprs[i]))
			}
			parts = append(parts, "at: {"+strings.Join(as, ", ")+"}")
		}
		fmt.Fprintf(&b, "\t%s: {%s}\n", q(k), strings.Join(parts, ", "))
	}
	b.WriteString("}\n")
	return b.String()
}

func q(s string) string { return literal.String.Quote(s) }

func list(xs []string) string {
	qs := make([]string, len(xs))
	for i, x := range xs {
		qs[i] = q(x)
	}
	return "[" + strings.Join(qs, ", ") + "]"
}

// ---------------------------------------------------------------------------
// Syntax pass: where each path of the KB is declared. It reads the syntax
// trees only, so it works on files that do not evaluate. It keys every
// declaration by the same path as the evaluation pass, so the two merge.

const maxSummary = 80

// Syntactic kinds of a declaration.
const (
	sField   = "field"
	sDef     = "def"
	sPattern = "pattern"
	sDynamic = "dynamic" // label computed by a comprehension: (expr)
	sLet     = "let"
)

// site is one declaration of a path.
type site struct {
	loc  string // file:line, or file:start-end for a definition
	expr string // one-line summary of the declared value
}

// decl gathers the declarations of one path.
type decl struct {
	segs       []string
	kind       string
	sites      []site
	is         []string // definitions the declared value is unified with
	optional   bool
	required   bool
	conditions []string // locs of the comprehensions that guard it
}

type syntaxIndex struct {
	decls   map[string]*decl
	order   []string
	imports map[string][]string // import path → locs
	impOrd  []string

	rel   string   // current file
	guard []string // enclosing comprehensions
}

func newSyntaxIndex() *syntaxIndex {
	return &syntaxIndex{decls: map[string]*decl{}, imports: map[string][]string{}}
}

func (ix *syntaxIndex) loc(p token.Pos) string { return fmt.Sprintf("%s:%d", ix.rel, p.Line()) }

func (ix *syntaxIndex) get(segs []string, kind string) *decl {
	k := key(segs)
	d, ok := ix.decls[k]
	if !ok {
		d = &decl{segs: segs, kind: kind}
		ix.decls[k] = d
		ix.order = append(ix.order, k)
	}
	return d
}

func (ix *syntaxIndex) file(rel string, f *ast.File) {
	ix.rel = rel
	for spec := range f.ImportSpecs() {
		path, _ := literal.Unquote(spec.Path.Value)
		if _, ok := ix.imports[path]; !ok {
			ix.impOrd = append(ix.impOrd, path)
		}
		ix.imports[path] = append(ix.imports[path], ix.loc(spec.Pos()))
	}
	ix.decls_(nil, f.Decls)
}

// decls_ indexes the declarations of a struct located at path.
func (ix *syntaxIndex) decls_(path []string, decls []ast.Decl) {
	for _, d := range decls {
		switch d := d.(type) {
		case *ast.Field:
			ix.field(path, d)
		case *ast.EmbedDecl:
			for _, s := range structsOf(d.Expr) {
				ix.decls_(path, s.Elts)
			}
		case *ast.Comprehension:
			ix.guard = append(ix.guard, ix.loc(d.Pos()))
			for _, s := range structsOf(d.Value) {
				ix.decls_(path, s.Elts)
			}
			ix.guard = ix.guard[:len(ix.guard)-1]
		case *ast.LetClause:
			sub := extend(path, d.Ident.Name)
			dc := ix.get(sub, sLet)
			dc.sites = append(dc.sites, site{ix.loc(d.Pos()), summarize(d.Expr)})
		}
	}
}

func (ix *syntaxIndex) field(path []string, f *ast.Field) {
	seg, kind := labelSeg(f.Label)
	sub := extend(path, seg)
	d := ix.get(sub, kind)

	loc := ix.loc(f.Pos())
	if kind == sDef && f.End().Line() > f.Pos().Line() {
		loc = fmt.Sprintf("%s-%d", loc, f.End().Line())
	}
	d.sites = append(d.sites, site{loc, summarize(f.Value)})
	for _, e := range embedsOf(f.Value) {
		if !contains(d.is, e) {
			d.is = append(d.is, e)
		}
	}
	switch f.Constraint {
	case token.OPTION:
		d.optional = true
	case token.NOT:
		d.required = true
	}
	for _, g := range ix.guard {
		if !contains(d.conditions, g) {
			d.conditions = append(d.conditions, g)
		}
	}

	for _, s := range structsOf(f.Value) {
		ix.decls_(sub, s.Elts)
	}
}

// labelSeg turns a label into a path segment, written as the evaluation
// pass writes selectors, and gives its kind.
func labelSeg(l ast.Label) (string, string) {
	switch l := l.(type) {
	case *ast.Ident:
		switch {
		case strings.HasPrefix(l.Name, "#") || strings.HasPrefix(l.Name, "_#"):
			return l.Name, sDef
		case strings.HasPrefix(l.Name, "_"):
			return l.Name, sField // hidden field
		}
		return cue.Str(l.Name).String(), sField
	case *ast.BasicLit:
		// A quoted label is always a regular field, even "#x" or "_x".
		if s, err := literal.Unquote(l.Value); err == nil {
			return cue.Str(s).String(), sField
		}
		return l.Value, sField
	case *ast.ListLit:
		if len(l.Elts) == 1 {
			e := l.Elts[0]
			if a, ok := e.(*ast.Alias); ok { // [Name=string]
				e = a.Expr
			}
			return "[" + summarize(e) + "]", sPattern
		}
		return "[…]", sPattern
	case *ast.ParenExpr:
		return "(" + summarize(l.X) + ")", sDynamic
	case *ast.Interpolation:
		// "\(a)-\(b)" is written (\(a)-\(b)): the quotes add nothing.
		s := summarize(l)
		if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
			s = s[1 : len(s)-1]
		}
		return "(" + s + ")", sDynamic
	case *ast.Alias: // X=label
		if e, ok := l.Expr.(ast.Label); ok {
			return labelSeg(e)
		}
	}
	return "?", sField
}

// embedsOf lists the definitions a value is built from: references unified
// with & at the top level, and references embedded in its struct.
func embedsOf(v ast.Expr) []string {
	var out []string
	var walk func(e ast.Expr)
	walk = func(e ast.Expr) {
		switch e := e.(type) {
		case *ast.BinaryExpr:
			if e.Op == token.AND {
				walk(e.X)
				walk(e.Y)
				return
			}
		case *ast.ParenExpr:
			walk(e.X)
			return
		case *ast.StructLit:
			for _, d := range e.Elts {
				if em, ok := d.(*ast.EmbedDecl); ok {
					walk(em.Expr)
				}
			}
			return
		}
		if s := refName(e); s != "" {
			out = append(out, s)
		}
	}
	walk(v)
	return out
}

// refName returns "#Def", "#A.#B" or "pkg.#Def" if e refers to a definition.
func refName(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.Ident:
		if isDef(e.Name) {
			return e.Name
		}
	case *ast.SelectorExpr:
		sel, ok := e.Sel.(*ast.Ident)
		if !ok || !isDef(sel.Name) {
			return ""
		}
		switch x := e.X.(type) {
		case *ast.Ident:
			return x.Name + "." + sel.Name
		case *ast.SelectorExpr:
			if p := refName(x); p != "" {
				return p + "." + sel.Name
			}
		}
	}
	return ""
}

// structsOf returns the struct literals reachable through &, |, defaults and
// parentheses, i.e. the structs whose fields belong at the same path.
func structsOf(e ast.Expr) []*ast.StructLit {
	switch e := e.(type) {
	case *ast.StructLit:
		return []*ast.StructLit{e}
	case *ast.BinaryExpr:
		if e.Op == token.AND || e.Op == token.OR {
			return append(structsOf(e.X), structsOf(e.Y)...)
		}
	case *ast.ParenExpr:
		return structsOf(e.X)
	case *ast.UnaryExpr:
		if e.Op == token.MUL {
			return structsOf(e.X)
		}
	}
	return nil
}

// summarize renders a value on one short line, eliding struct bodies.
func summarize(e ast.Expr) string {
	s := strings.Join(strings.Fields(render(e)), " ")
	if r := []rune(s); len(r) > maxSummary {
		s = string(r[:maxSummary-1]) + "…"
	}
	return s
}

func render(e ast.Expr) string {
	switch e := e.(type) {
	case nil:
		return ""
	case *ast.StructLit:
		if len(e.Elts) == 0 {
			return "{}"
		}
		return "{…}"
	case *ast.BinaryExpr:
		return render(e.X) + " " + e.Op.String() + " " + render(e.Y)
	case *ast.ParenExpr:
		return "(" + render(e.X) + ")"
	case *ast.UnaryExpr:
		return e.Op.String() + render(e.X)
	}
	b, err := format.Node(e)
	if err != nil {
		return "?"
	}
	return string(b)
}
