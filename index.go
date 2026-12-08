// The index subcommand writes an index of the KB for an agent, as CUE.
//
// The index describes the shape of the KB, not each of its values:
// siblings that share a shape (the fields of a pattern, the fields a
// comprehension generates, or similar structs) are merged into one
// [string] entry, with a count, some of their names, their types and the
// files that declare them. An agent reads the index to learn how the KB is
// organized and typed, then queries the KB for values and greps the files
// that the index names.
//
// The index merges two passes:
//
//   - syntax (the second part of this file): the files that declare each
//     path, and the definitions each declaration is unified with. It always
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
	"sort"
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

// Limits of the index, to keep it short.
const (
	maxKeys     = 8 // names listed for a merged entry
	maxExamples = 3 // distinct values listed when they differ
	minSimilar  = 3 // similar sibling structs merged without a pattern
)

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

// node is one path of the KB, as evaluation and syntax describe it.
type node struct {
	seg      string
	kind     string // evaluated kind, or "let"
	value    string // final value as CUE, when concrete and short
	typ      string // constraint, when it says more than value
	is       []string
	oneOf    []string  // definitions of a disjunction it is declared as
	val      cue.Value // evaluated value, when the KB evaluates
	top      cue.Value // the instance that val comes from
	in       []string  // instances that have the path
	more     []string  // values of other instances, when they differ
	kinds    []string  // kinds of other instances, when they differ
	mixedTyp bool      // instances give different types
	files    []string
	optional bool
	required bool
	declared bool   // a file declares this path itself
	alias    string // for a pattern: N in [N=string]
	label    *labelRef
	index    bool   // an element of a list: [0], [1], ...
	wild     string // sPattern for [..], sDynamic for (..), else ""
	kids     []*node
	byName   map[string]*node
}

func (n *node) child(seg string) *node {
	if c, ok := n.byName[seg]; ok {
		return c
	}
	if n.byName == nil {
		n.byName = map[string]*node{}
	}
	c := &node{seg: seg}
	switch {
	case isIndex(seg):
		c.index = true
	case seg == elemSeg:
		c.wild = sElem
	case strings.HasPrefix(seg, "["):
		c.wild = sPattern
	case strings.HasPrefix(seg, "("):
		c.wild = sDynamic
	}
	n.byName[seg] = c
	n.kids = append(n.kids, c)
	return c
}

func (n *node) at(segs []string) *node {
	for _, s := range segs {
		n = n.child(s)
	}
	return n
}

// def is one line of defs.
type def struct {
	name       string
	files      []string
	embeds     []string
	embeddedBy []string
	oneOf      []string    // the definitions of its disjunction: #A | #B
	fields     [][2]string // relative path, type
	in         []string    // instances that have it
}

type index struct {
	pkg       string
	instances []*instance
	merged    bool
	imports   map[string][]string // import path → files
	excluded  []string            // files that build attributes exclude
	impOrd    []string
	errors    []string

	defs     map[string]*def
	defOrder []string
	root     *node
	shape    *shape
	maxDepth int // paths deeper than this are not written (0: no limit)
}

func buildIndex(kf *kbFiles, maxDepth int) *index {
	ix := &index{
		pkg:       kf.pkg,
		instances: kf.instances,
		merged:    kf.merged,
		excluded:  kf.excluded,
		imports:   map[string][]string{},
		defs:      map[string]*def{},
		root:      &node{},
		maxDepth:  maxDepth,
	}
	ix.errors = append(ix.errors, kf.parseErrs...)
	ix.errors = append(ix.errors, kf.tagErrs...)

	sx := newSyntaxIndex()
	for _, p := range kf.files {
		sx.file(p.rel, p.f)
	}
	for _, p := range sx.impOrd {
		ix.impOrd = append(ix.impOrd, p)
		for _, loc := range sx.imports[p] {
			ix.imports[p] = addUnique(ix.imports[p], fileOf(loc))
		}
	}

	ctx := cuecontext.New()
	if len(kf.parseErrs) == 0 {
		for _, in := range kf.instances {
			v, err := in.eval(ctx)
			if err != nil {
				for _, e := range errorLines(err, kf) {
					if len(kf.instances) > 1 {
						e = "instance " + in.name + ": " + e
					}
					ix.errors = append(ix.errors, e)
				}
				continue
			}
			ev := &evaluator{ix: ix, in: in.name, top: v}
			ev.walk(v, nil)
		}
	}
	ix.merge(sx)
	sh := &shaper{ctx: ctx}
	sh.inherit(ix.root)
	ix.resolve(ix.root)
	ix.shape = sh.shape(ix.root, 0)
	return ix
}

// errorLines renders each error on one line, with KB-relative positions.
func errorLines(err error, kf *kbFiles) []string {
	var out []string
	for _, e := range errors.Errors(err) {
		msg := e.Error()
		var locs []string
		for _, p := range errors.Positions(e) {
			name := p.Filename()
			if abs, e := filepath.Abs(name); e == nil {
				if rel, e := filepath.Rel(kf.base, abs); e == nil {
					name = rel
				}
			}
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

// evaluator walks the value of one instance into the tree of the index.
type evaluator struct {
	ix  *index
	in  string    // name of the instance
	top cue.Value // value of the instance
}

// visit records the value v of the path segs.
func (ev *evaluator) visit(segs []string, v cue.Value) *node {
	n := ev.ix.root.at(segs)
	n.in = addUnique(n.in, ev.in)
	if !n.val.Exists() && n.kind == "" {
		n.val, n.top = v, ev.top
		describe(n, v)
		return n
	}
	// Another instance has the path too: keep what differs.
	d := &node{}
	describe(d, v)
	if d.kind != "" && d.kind != n.kind {
		n.kinds = addUnique(n.kinds, d.kind)
	}
	if d.value != "" && d.value != n.value {
		n.more = addUnique(n.more, d.value)
	}
	if d.typ != n.typ {
		n.mixedTyp = true
	}
	return n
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
		n := ev.visit(sub, fv)
		switch sel.ConstraintType() {
		case cue.OptionalConstraint:
			n.optional = true
		case cue.RequiredConstraint:
			n.required = true
		}
		ev.descend(fv, sub)
	}
}

// descend walks into the fields of a struct or the elements of a list.
func (ev *evaluator) descend(v cue.Value, segs []string) {
	switch v.IncompleteKind() {
	case cue.StructKind:
		ev.walk(v, segs)
	case cue.ListKind:
		ev.list(v, segs)
	}
}

// list records the element type of a list as [int] and its elements as
// [0], [1], ...: the shape merges them into one [int] entry. A list of
// scalars is not walked: its value or type says enough.
func (ev *evaluator) list(v cue.Value, segs []string) {
	var elems []cue.Value
	if it, err := v.List(); err == nil {
		for it.Next() {
			elems = append(elems, it.Value())
		}
	}
	elem := v.LookupPath(cue.MakePath(cue.AnyIndex))
	composite := false
	for _, e := range elems {
		composite = composite || isComposite(e.IncompleteKind())
	}
	if len(elems) == 0 && elem.Exists() {
		k := elem.IncompleteKind()
		composite = k != cue.TopKind && isComposite(k)
	}
	if !composite {
		return
	}
	if elem.Exists() {
		sub := extend(segs, elemSeg)
		n := ev.ix.root.at(sub)
		n.in = addUnique(n.in, ev.in)
		if n.kind == "" {
			describe(n, elem)
		}
		ev.descend(elem, sub)
	}
	for i, e := range elems {
		sub := extend(segs, fmt.Sprintf("[%d]", i))
		ev.visit(sub, e)
		ev.descend(e, sub)
	}
}

func isComposite(k cue.Kind) bool { return k&(cue.StructKind|cue.ListKind) != 0 }

// describe sets the kind, value and type of n from the evaluated value v.
func describe(n *node, v cue.Value) {
	k := v.IncompleteKind()
	if k == cue.BottomKind {
		// An error, as in the constraint of a pattern whose value uses
		// the label: the paths it covers have the kinds.
		return
	}
	n.kind = k.String()
	if k == cue.StructKind {
		return
	}
	list := k == cue.ListKind
	val := v
	d, hasDefault := v.Default()
	if hasDefault {
		val = d
	}
	if val.IsConcrete() {
		if s := exprString(val.Syntax(cue.Final())); s != "" && !strings.Contains(s, "\n") && len(s) <= maxSummary {
			n.value = s
		}
	}
	if (!v.IsConcrete() || hasDefault) && !list { // a list is described by [int]
		if t := oneLine(v.Syntax()); t != n.value {
			n.typ = t
		}
	}
}

// def records a top-level definition with its expanded fields.
func (ev *evaluator) def(name string, v cue.Value) {
	d := ev.ix.def(name)
	seen := len(d.in) > 0
	d.in = addUnique(d.in, ev.in)
	if seen {
		return // the fields of the first instance that has it
	}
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
// Merge of the two passes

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
		if isDef(dc.segs[0]) {
			if len(dc.segs) == 1 {
				d := ix.def(dc.segs[0])
				for _, s := range dc.sites {
					d.files = addUnique(d.files, fileOf(s.loc))
				}
				d.embeds = dc.is
				d.oneOf = dc.oneOf
			}
			continue // fields of definitions are listed in defs
		}
		n := ix.root.at(dc.segs)
		if n.kind == "" && dc.kind == sLet {
			n.kind = sLet
		}
		n.declared = true
		for _, s := range dc.sites {
			n.files = addUnique(n.files, fileOf(s.loc))
		}
		for _, d := range dc.is {
			n.is = addUnique(n.is, d)
		}
		for _, d := range dc.oneOf {
			n.oneOf = addUnique(n.oneOf, d)
		}
		if dc.alias != "" {
			n.alias = dc.alias
		}
		if dc.label != nil {
			n.label = dc.label
		}
		n.optional = n.optional || dc.optional
		n.required = n.required || dc.required
	}

	// Reverse edges of the taxonomy.
	for _, name := range ix.defOrder {
		for _, em := range ix.defs[name].embeds {
			if p, ok := ix.defs[em]; ok {
				p.embeddedBy = addUnique(p.embeddedBy, name)
			}
		}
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

func fileOf(loc string) string { return loc[:strings.LastIndex(loc, ":")] }

func addUnique(xs []string, x string) []string {
	if contains(xs, x) {
		return xs
	}
	return append(xs, x)
}

// ---------------------------------------------------------------------------
// Shape: merge siblings that share a shape

// shape is one entry of paths: one path, or several merged ones.
type shape struct {
	seg      string
	count    int      // paths it stands for
	kinds    []string // evaluated kinds, in first-seen order
	values   []string // distinct values, up to maxExamples+1
	valued   int      // paths that have a value
	typ      string
	typed    int  // paths that have typ
	mixedTyp bool // the paths have different types
	is       map[string]int
	isOrder  []string
	oneOf    []string
	files    []string
	keys     []string // names of the merged paths, up to maxKeys
	optional bool
	required bool
	inferred bool      // merged because similar, not because of a pattern
	match    string    // for a pattern of the KB: its label constraint
	alias    string    // for a pattern of the KB: N in [N=string]
	label    *labelRef // the value is computed from a pattern's label
	in       []string  // instances that have the paths
	kids     []*shape
}

type shaper struct{ ctx *cue.Context }

// shape returns the shape of n. depth is the number of labels above n.
func (sh *shaper) shape(n *node, depth int) *shape {
	s := &shape{seg: n.seg, count: 1, typ: n.typ, files: append([]string(nil), n.files...),
		optional: n.optional, required: n.required, is: map[string]int{},
		mixedTyp: n.mixedTyp, in: append([]string(nil), n.in...)}
	if n.typ != "" {
		s.typed = 1
	}
	if n.wild == sPattern && n.declared {
		s.match, s.alias = n.seg[1:len(n.seg)-1], n.alias
	}
	s.label = n.label
	if n.kind != "" {
		s.kinds = append([]string{n.kind}, n.kinds...)
	}
	if n.value != "" {
		s.values, s.valued = append([]string{n.value}, n.more...), 1
		if len(s.values) > maxExamples+1 {
			s.values = s.values[:maxExamples+1]
		}
	}
	for _, d := range n.is {
		s.addIs(d, 1)
	}
	s.oneOf = append([]string(nil), n.oneOf...)

	kids := make([]*shape, len(n.kids))
	for i, c := range n.kids {
		kids[i] = sh.shape(c, depth+1)
	}

	// Assign the regular fields to the pattern or the comprehension that
	// covers them.
	owner := make([]int, len(n.kids)) // index of the wild kid, or -1
	members := map[int][]int{}
	elems := -1 // the [int] kid that the elements of a list merge into
	for i, c := range n.kids {
		if c.wild == sElem {
			elems = i
		}
	}
	var loneElems []int // elements of a list with no element type
	for i, c := range n.kids {
		owner[i] = -1
		if c.index {
			if elems >= 0 {
				owner[i] = elems
				members[elems] = append(members[elems], i)
			} else {
				loneElems = append(loneElems, i)
			}
			continue
		}
		if c.wild != "" || isDef(c.seg) || strings.HasPrefix(c.seg, "_") {
			continue
		}
		for j, p := range n.kids {
			if p.wild == sPattern && sh.matches(p.seg, c.seg) {
				owner[i] = j
				break
			}
		}
		if owner[i] < 0 && !c.declared {
			for j, p := range n.kids {
				if p.wild == sDynamic {
					owner[i] = j
					break
				}
			}
		}
		if owner[i] >= 0 {
			members[owner[i]] = append(members[owner[i]], i)
		}
	}

	// Merge similar structs that no pattern covers.
	firstElem := -1
	if len(loneElems) > 0 {
		firstElem = loneElems[0]
		for _, i := range loneElems {
			owner[i] = firstElem
		}
		members[firstElem] = loneElems
	}

	var loose []int
	for i, c := range n.kids {
		if owner[i] < 0 && c.wild == "" && !c.index && !isDef(c.seg) && len(kids[i].kids) > 0 {
			loose = append(loose, i)
		}
	}
	inferred := -1
	if depth > 0 && len(loose) >= minSimilar && similar(kids, loose) {
		inferred = loose[0]
		for _, i := range loose {
			owner[i] = inferred
		}
		members[inferred] = loose
	}

	for i := range n.kids {
		switch {
		case n.kids[i].wild != "":
			m := kids[i].template()
			for _, j := range members[i] {
				m.absorb(kids[j], keyName(n.kids[j]))
			}
			s.kids = append(s.kids, m)
		case i == firstElem:
			m := &shape{seg: elemSeg, is: map[string]int{}}
			for _, j := range members[i] {
				m.absorb(kids[j], "")
			}
			s.kids = append(s.kids, m)
		case i == inferred:
			m := &shape{seg: "[string]", is: map[string]int{}, inferred: true}
			for _, j := range members[i] {
				m.absorb(kids[j], segName(n.kids[j].seg))
			}
			s.kids = append(s.kids, m)
		case owner[i] < 0:
			s.kids = append(s.kids, kids[i])
		}
	}
	return s
}

// inherit gives each field the definitions that the patterns matching it
// are declared as, at every level: with services: [string]: [string]: #S,
// each service is a #S, and so is the copy of the inner pattern that
// evaluation makes for each team.
func (sh *shaper) inherit(n *node) {
	for _, p := range n.kids {
		for _, r := range n.kids {
			switch {
			case p.wild == sPattern && r.wild == "" && !r.index && sh.matches(p.seg, r.seg):
				sh.apply(r, p)
			case p.wild == sElem && r.index:
				sh.apply(r, p)
			}
		}
	}
	for _, c := range n.kids {
		sh.inherit(c)
	}
}

// apply gives r, a field that pattern p covers, the definitions of p and of
// its sub-fields.
func (sh *shaper) apply(r, p *node) {
	for _, d := range p.is {
		r.is = addUnique(r.is, d)
	}
	for _, d := range p.oneOf {
		r.oneOf = addUnique(r.oneOf, d)
	}
	for _, pk := range p.kids {
		for _, rk := range r.kids {
			switch {
			case rk.seg == pk.seg:
				sh.apply(rk, pk)
			case pk.wild == sPattern && rk.wild == "" && !rk.index && sh.matches(pk.seg, rk.seg):
				sh.apply(rk, pk)
			case pk.wild == sElem && rk.index:
				sh.apply(rk, pk)
			}
		}
	}
}

// resolve adds to is the definitions of a disjunction that each path's
// value is: those that unify with the value without a conflict. If
// several do, because the value is still open, the ones that make it
// complete are kept, if any.
//
// A path declared as a definition that is itself a disjunction (#Any: #A |
// #B) is resolved the same way, against the branches of the definition.
func (ix *index) resolve(n *node) {
	kb := n.top
	candidates := append([]string(nil), n.oneOf...)
	for i := 0; i < len(n.is); i++ {
		if d, ok := ix.defs[n.is[i]]; ok {
			for _, b := range d.oneOf {
				candidates = addUnique(candidates, b)
			}
		}
	}
	if len(candidates) > 0 && n.wild == "" && n.val.Exists() {
		var fits, complete []string
		for _, d := range candidates {
			dv := kb.LookupPath(cue.ParsePath(d))
			if !dv.Exists() {
				continue
			}
			u := dv.Unify(n.val)
			if u.Err() != nil || u.Validate() != nil {
				continue
			}
			fits = append(fits, d)
			if u.Validate(cue.Concrete(true)) == nil {
				complete = append(complete, d)
			}
		}
		if len(fits) > 1 && len(complete) > 0 {
			fits = complete
		}
		for _, d := range fits {
			n.is = addUnique(n.is, d)
		}
	}
	for _, c := range n.kids {
		ix.resolve(c)
	}
}

// keyName returns the name to list in keys for a merged path: none for
// the elements of a list.
func keyName(n *node) string {
	if n.index {
		return ""
	}
	return segName(n.seg)
}

// isIndex reports whether seg is a list index: [0], [1], ...
func isIndex(seg string) bool {
	if len(seg) < 3 || seg[0] != '[' || seg[len(seg)-1] != ']' {
		return false
	}
	for _, r := range seg[1 : len(seg)-1] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// segName returns the name a segment stands for: "pay-db" for "\"pay-db\"".
func segName(seg string) string {
	if strings.HasPrefix(seg, `"`) {
		if u, err := literal.Unquote(seg); err == nil {
			return u
		}
	}
	return seg
}

// matches reports whether the label seg satisfies the pattern [expr].
func (sh *shaper) matches(pattern, seg string) bool {
	expr := pattern[1 : len(pattern)-1]
	if expr == "…" {
		return true
	}
	name := segName(seg)
	p := sh.ctx.CompileString(expr)
	return p.Err() == nil && p.Unify(sh.ctx.Encode(name)).Err() == nil
}

// similar reports whether the structs at idx have mostly the same fields:
// on average, each has at least half of all the fields seen.
func similar(kids []*shape, idx []int) bool {
	all := map[string]bool{}
	for _, i := range idx {
		for _, c := range kids[i].kids {
			all[c.seg] = true
		}
	}
	total := 0.0
	for _, i := range idx {
		total += float64(len(kids[i].kids)) / float64(len(all))
	}
	return total/float64(len(idx)) >= 0.5
}

// template is a copy of a pattern's shape that stands for no path yet.
func (s *shape) template() *shape {
	t := &shape{seg: s.seg, kinds: s.kinds, typ: s.typ, mixedTyp: s.mixedTyp,
		files: append([]string(nil), s.files...), is: map[string]int{},
		oneOf: append([]string(nil), s.oneOf...),
		match: s.match, alias: s.alias, label: s.label,
		optional: s.optional, required: s.required, inferred: s.inferred}
	for _, c := range s.kids {
		t.kids = append(t.kids, c.template())
	}
	return t
}

// absorb merges the shape of the path named name into s.
func (s *shape) absorb(o *shape, name string) {
	if name != "" && len(s.keys) < maxKeys && !contains(s.keys, name) {
		s.keys = append(s.keys, name)
	}
	s.merge(o)
}

func (s *shape) merge(o *shape) {
	s.count += o.count
	for _, k := range o.kinds {
		s.kinds = addUnique(s.kinds, k)
	}
	for _, v := range o.values {
		if len(s.values) <= maxExamples {
			s.values = addUnique(s.values, v)
		}
	}
	s.valued += o.valued
	switch {
	case o.typ == "":
	case s.typ == "":
		s.typ = o.typ
	case s.typ != o.typ:
		s.mixedTyp = true
	}
	s.typed += o.typed
	s.mixedTyp = s.mixedTyp || o.mixedTyp
	for _, d := range o.isOrder {
		s.addIs(d, o.is[d])
	}
	for _, f := range o.files {
		s.files = addUnique(s.files, f)
	}
	for _, i := range o.in {
		s.in = addUnique(s.in, i)
	}
	for _, k := range o.keys {
		if len(s.keys) < maxKeys {
			s.keys = addUnique(s.keys, k)
		}
	}
	for _, d := range o.oneOf {
		s.oneOf = addUnique(s.oneOf, d)
	}
	if s.match == "" {
		s.match, s.alias = o.match, o.alias
	}
	if s.label == nil {
		s.label = o.label
	}
	s.optional = s.optional || o.optional
	s.required = s.required || o.required
	for _, oc := range o.kids {
		var sc *shape
		for _, c := range s.kids {
			if c.seg == oc.seg {
				sc = c
				break
			}
		}
		if sc == nil {
			sc = oc.template()
			s.kids = append(s.kids, sc)
		}
		sc.merge(oc)
	}
}

func (s *shape) addIs(d string, n int) {
	if _, ok := s.is[d]; !ok {
		s.isOrder = append(s.isOrder, d)
	}
	s.is[d] += n
}

// ---------------------------------------------------------------------------
// Output

func (ix *index) cue(cuePkg string) string {
	type line struct {
		key   string
		s     *shape
		count bool     // write the count: the path is merged or under a merged one
		in    []string // instances, when they differ from the parent's
	}
	var lines []line
	usedAt := map[string]map[string]int{}
	usedOrd := map[string][]string{}
	all := ix.instanceNames()
	var walk func(s *shape, path []string, parentIn []string)
	walk = func(s *shape, path []string, parentIn []string) {
		for _, c := range s.kids {
			p := extend(path, c.seg)
			k := key(p)
			in := ix.ordered(c.in)
			var show []string
			if len(in) == 0 {
				in = parentIn // known by syntax only
			} else if len(all) > 1 && !equal(in, parentIn) {
				show = in
			}
			if ix.maxDepth == 0 || len(p) <= ix.maxDepth {
				lines = append(lines, line{k, c, s.count != 1 || c.count != 1, show})
			}
			for _, d := range c.isOrder {
				for _, a := range ix.ancestors([]string{d}) {
					if usedAt[a] == nil {
						usedAt[a] = map[string]int{}
					}
					if _, ok := usedAt[a][k]; !ok {
						usedOrd[a] = append(usedOrd[a], k)
					}
					usedAt[a][k] += c.is[d]
				}
			}
			walk(c, p, in)
		}
	}
	walk(ix.shape, nil, all)

	var b strings.Builder
	b.WriteString(strings.Replace(schema, "package kbindex", "package "+cuePkg, 1))
	b.WriteString("\n// ---------------------------------------------------------------------------\n")
	b.WriteString("// Data\n\n")

	fmt.Fprintf(&b, "pkg: %s\n", q(ix.pkg))
	if ix.merged {
		b.WriteString("layout: \"merged\"\n")
	}
	if len(all) > 1 {
		b.WriteString("instances: {\n")
		for _, in := range ix.instances {
			fmt.Fprintf(&b, "\t%s: {files: %s}\n", q(in.name), list(in.own))
		}
		b.WriteString("}\n")
	}
	if len(ix.impOrd) > 0 {
		b.WriteString("imports: {\n")
		for _, p := range ix.impOrd {
			fmt.Fprintf(&b, "\t%s: %s\n", q(p), list(ix.imports[p]))
		}
		b.WriteString("}\n")
	}
	if len(ix.excluded) > 0 {
		fmt.Fprintf(&b, "excluded: %s\n", list(ix.excluded))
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
		if len(d.files) > 0 {
			parts = append(parts, "files: "+list(d.files))
		}
		if len(d.embeds) > 0 {
			parts = append(parts, "embeds: "+list(d.embeds))
		}
		if len(d.embeddedBy) > 0 {
			parts = append(parts, "embeddedBy: "+list(d.embeddedBy))
		}
		if len(d.oneOf) > 0 {
			parts = append(parts, "oneOf: "+list(d.oneOf))
		}
		if in := ix.ordered(d.in); len(all) > 1 && len(in) > 0 && !equal(in, all) {
			parts = append(parts, "in: "+list(in))
		}
		if len(d.fields) > 0 {
			var fs []string
			for _, f := range d.fields {
				fs = append(fs, q(f[0])+": "+q(f[1]))
			}
			parts = append(parts, "fields: {"+strings.Join(fs, ", ")+"}")
		}
		if len(usedOrd[name]) > 0 {
			var us []string
			for _, k := range usedOrd[name] {
				us = append(us, fmt.Sprintf("%s: %d", q(k), usedAt[name][k]))
			}
			parts = append(parts, "usedAt: {"+strings.Join(us, ", ")+"}")
		}
		fmt.Fprintf(&b, "\t%s: {%s}\n", q(name), strings.Join(parts, ", "))
	}
	b.WriteString("}\n")

	b.WriteString("paths: {\n")
	for _, l := range lines {
		parts := l.s.fields(l.count)
		if len(l.in) > 0 {
			parts = append(parts, "in: "+list(l.in))
		}
		fmt.Fprintf(&b, "\t%s: {%s}\n", q(l.key), strings.Join(parts, ", "))
	}
	b.WriteString("}\n")
	return b.String()
}

// fields writes the fields of one entry of paths.
func (s *shape) fields(count bool) []string {
	var parts []string
	if len(s.kinds) > 0 {
		parts = append(parts, "kind: "+q(strings.Join(s.kinds, " | ")))
	}
	if count {
		parts = append(parts, fmt.Sprintf("count: %d", s.count))
	}
	if len(s.keys) > 0 {
		parts = append(parts, "keys: "+list(s.keys))
	}
	switch {
	case len(s.values) == 1 && s.valued == s.count:
		parts = append(parts, "value: "+s.values[0])
	case len(s.values) > 0:
		ex := s.values
		if len(ex) > maxExamples {
			ex = ex[:maxExamples]
		}
		parts = append(parts, "examples: ["+strings.Join(ex, ", ")+"]")
	}
	if s.label != nil {
		l := "label: {alias: " + q(s.label.alias) + ", pattern: " + q(s.label.pattern)
		if s.label.expr != "" {
			l += ", expr: " + q(s.label.expr)
		}
		parts = append(parts, l+"}")
	} else if s.typ != "" && !s.mixedTyp && s.typed == s.count {
		parts = append(parts, "type: "+q(s.typ))
	}
	if len(s.isOrder) > 0 {
		all := true
		for _, d := range s.isOrder {
			all = all && s.is[d] == s.count
		}
		if all {
			parts = append(parts, "is: "+list(s.isOrder))
		} else {
			order := append([]string(nil), s.isOrder...)
			sort.SliceStable(order, func(i, j int) bool { return s.is[order[i]] > s.is[order[j]] })
			var is []string
			for _, d := range order {
				is = append(is, fmt.Sprintf("%s: %d", q(d), s.is[d]))
			}
			parts = append(parts, "is: {"+strings.Join(is, ", ")+"}")
		}
	}
	if len(s.oneOf) > 0 {
		parts = append(parts, "oneOf: "+list(s.oneOf))
	}
	if s.optional {
		parts = append(parts, "optional: true")
	}
	if s.required {
		parts = append(parts, "required: true")
	}
	if s.inferred {
		parts = append(parts, "inferred: true")
	}
	if s.match != "" {
		p := "pattern: {match: " + q(s.match)
		if s.alias != "" {
			p += ", alias: " + q(s.alias)
		}
		parts = append(parts, p+"}")
	}
	// The inverted index of files is kept for structs only: a field is
	// found by a grep of its label in the files of its struct.
	if len(s.files) > 0 && s.isStruct() {
		files := append([]string(nil), s.files...)
		sort.Strings(files)
		parts = append(parts, "files: "+list(files))
	}
	return parts
}

// isStruct reports whether the entry is a struct. When the KB does not
// evaluate, kinds are unknown: an entry with fields is a struct.
func (s *shape) isStruct() bool {
	if len(s.kinds) == 0 {
		return len(s.kids) > 0
	}
	return contains(s.kinds, "struct")
}

// instanceNames returns the names of the instances, in order.
func (ix *index) instanceNames() []string {
	var ns []string
	for _, in := range ix.instances {
		ns = append(ns, in.name)
	}
	return ns
}

// ordered returns the instances of names in the order of the index.
func (ix *index) ordered(names []string) []string {
	var out []string
	for _, in := range ix.instances {
		if contains(names, in.name) {
			out = append(out, in.name)
		}
	}
	return out
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func q(s string) string { return literal.String.Quote(s) }

func list(xs []string) string {
	qs := make([]string, len(xs))
	for i, x := range xs {
		qs[i] = q(x)
	}
	return "[" + strings.Join(qs, ", ") + "]"
}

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
	sElem    = "elem" // the elements of a list: [int]
)

// elemSeg is the segment that stands for all the elements of a list.
const elemSeg = "[int]"

// site is one declaration of a path.
type site struct {
	loc string // file:line
}

// decl gathers the declarations of one path.
type decl struct {
	segs     []string
	kind     string
	sites    []site
	is       []string // definitions the declared value is unified with
	oneOf    []string // definitions of a disjunction the value is one of
	alias    string   // for a pattern: N in [N=string]
	label    *labelRef
	optional bool
	required bool
}

// labelRef says that a value is computed from the label of a pattern:
// name: N in [N=string]: {name: N}.
type labelRef struct {
	alias   string // the alias of the pattern's label
	pattern string // the key of the pattern
	expr    string // the value, when it is more than the alias
}

// aliasScope is a pattern alias that the fields below the pattern can use.
type aliasScope struct {
	name    string
	pattern []string
}

type syntaxIndex struct {
	decls   map[string]*decl
	order   []string
	imports map[string][]string // import path → locs
	impOrd  []string

	rel     string       // current file
	aliases []aliasScope // pattern aliases in scope, innermost last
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
			for _, s := range structsOf(d.Value) {
				ix.decls_(path, s.Elts)
			}
		case *ast.LetClause:
			sub := extend(path, d.Ident.Name)
			dc := ix.get(sub, sLet)
			dc.sites = append(dc.sites, site{ix.loc(d.Pos())})
		}
	}
}

func (ix *syntaxIndex) field(path []string, f *ast.Field) {
	seg, kind := labelSeg(f.Label)
	sub := extend(path, seg)
	d := ix.get(sub, kind)

	d.sites = append(d.sites, site{ix.loc(f.Pos())})
	if r := ix.labelRefOf(f.Value); r != nil && d.label == nil {
		d.label = r
	}
	for _, e := range embedsOf(f.Value) {
		d.is = addUnique(d.is, e)
	}
	for _, e := range disjunctsOf(f.Value) {
		d.oneOf = addUnique(d.oneOf, e)
	}
	switch f.Constraint {
	case token.OPTION:
		d.optional = true
	case token.NOT:
		d.required = true
	}

	// [N=string]: N is in scope in the value of the pattern.
	if a := patternAlias(f.Label); a != "" {
		d.alias = a
		ix.aliases = append(ix.aliases, aliasScope{a, sub})
		defer func() { ix.aliases = ix.aliases[:len(ix.aliases)-1] }()
	}
	for _, s := range structsOf(f.Value) {
		ix.decls_(sub, s.Elts)
	}
	ix.lists(sub, f.Value)
}

// patternAlias returns N for the label [N=string], or "".
func patternAlias(l ast.Label) string {
	if ll, ok := l.(*ast.ListLit); ok && len(ll.Elts) == 1 {
		if a, ok := ll.Elts[0].(*ast.Alias); ok {
			return a.Ident.Name
		}
	}
	return ""
}

// labelRefOf reports whether the value v uses the alias of a pattern in
// scope, without looking into struct literals (their fields are indexed on
// their own).
func (ix *syntaxIndex) labelRefOf(v ast.Expr) *labelRef {
	var ref *labelRef
	ast.Walk(v, func(n ast.Node) bool {
		if ref != nil {
			return false
		}
		switch n := n.(type) {
		case *ast.StructLit:
			return false
		case *ast.Ident:
			for i := len(ix.aliases) - 1; i >= 0; i-- {
				if a := ix.aliases[i]; a.name == n.Name {
					ref = &labelRef{alias: a.name, pattern: key(a.pattern)}
					break
				}
			}
		}
		return true
	}, nil)
	if ref != nil {
		if e := summarize(v); e != ref.alias {
			ref.expr = e
		}
	}
	return ref
}

// lists indexes the list literals of a value at path: [...T] declares the
// type of all the elements, at [int]; each element declares [0], [1], ...
func (ix *syntaxIndex) lists(path []string, v ast.Expr) {
	for _, l := range listsOf(v) {
		i := 0
		for _, e := range l.Elts {
			sub := extend(path, elemSeg)
			if el, ok := e.(*ast.Ellipsis); ok {
				if el.Type == nil {
					continue
				}
				e = el.Type
			} else {
				sub = extend(path, fmt.Sprintf("[%d]", i))
				i++
			}
			if len(structsOf(e)) == 0 && len(listsOf(e)) == 0 &&
				len(embedsOf(e)) == 0 && len(disjunctsOf(e)) == 0 {
				continue // a scalar: the list's value says enough
			}
			d := ix.get(sub, sElem)
			d.sites = append(d.sites, site{ix.loc(e.Pos())})
			for _, x := range embedsOf(e) {
				d.is = addUnique(d.is, x)
			}
			for _, x := range disjunctsOf(e) {
				d.oneOf = addUnique(d.oneOf, x)
			}
			for _, s := range structsOf(e) {
				ix.decls_(sub, s.Elts)
			}
			ix.lists(sub, e)
		}
	}
}

// listsOf returns the list literals reachable through &, |, defaults and
// parentheses.
func listsOf(e ast.Expr) []*ast.ListLit {
	switch e := e.(type) {
	case *ast.ListLit:
		return []*ast.ListLit{e}
	case *ast.BinaryExpr:
		if e.Op == token.AND || e.Op == token.OR {
			return append(listsOf(e.X), listsOf(e.Y)...)
		}
	case *ast.ParenExpr:
		return listsOf(e.X)
	case *ast.UnaryExpr:
		if e.Op == token.MUL {
			return listsOf(e.X)
		}
	}
	return nil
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

// disjunctsOf lists the definitions of the disjunctions a value is unified
// with: #A | #B, *#A | #B, (#A | #B) & {...} and #A & {...} | #B all give
// #A and #B.
func disjunctsOf(v ast.Expr) []string {
	var out []string
	var branches func(e ast.Expr)
	branches = func(e ast.Expr) {
		switch e := e.(type) {
		case *ast.BinaryExpr:
			if e.Op == token.OR {
				branches(e.X)
				branches(e.Y)
				return
			}
		case *ast.ParenExpr:
			branches(e.X)
			return
		case *ast.UnaryExpr:
			if e.Op == token.MUL { // the default branch
				branches(e.X)
				return
			}
		}
		out = append(out, embedsOf(e)...)
	}
	var walk func(e ast.Expr)
	walk = func(e ast.Expr) {
		switch e := e.(type) {
		case *ast.BinaryExpr:
			switch e.Op {
			case token.AND:
				walk(e.X)
				walk(e.Y)
			case token.OR:
				branches(e)
			}
		case *ast.ParenExpr:
			walk(e.X)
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
	case *ast.ListLit:
		var elts []string
		for _, x := range e.Elts {
			elts = append(elts, render(x))
		}
		return "[" + strings.Join(elts, ", ") + "]"
	case *ast.Ellipsis:
		return "..." + render(e.Type)
	case *ast.CallExpr:
		var args []string
		for _, x := range e.Args {
			args = append(args, render(x))
		}
		return render(e.Fun) + "(" + strings.Join(args, ", ") + ")"
	case *ast.SelectorExpr:
		return render(e.X) + "." + render(e.Sel.(ast.Expr))
	case *ast.IndexExpr:
		return render(e.X) + "[" + render(e.Index) + "]"
	}
	b, err := format.Node(e)
	if err != nil {
		return "?"
	}
	return string(b)
}
