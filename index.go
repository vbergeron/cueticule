// The index subcommand writes a map of the KB for an agent, as CUE.
//
// The map has one line per path, so it can be read top to bottom, grepped,
// and queried with "cueticule query". It merges two passes:
//
//   - syntax (syntax.go): where each path is declared, and which definitions
//     each declaration is unified with. It always works, even on files that
//     do not evaluate;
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

func indexOf(xs []string, x string) int {
	for i, y := range xs {
		if y == x {
			return i
		}
	}
	return -1
}
