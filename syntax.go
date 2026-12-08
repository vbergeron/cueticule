// The syntax pass of the index: where each path of the KB is declared.
// It reads the syntax trees only, so it works on files that do not
// evaluate. It keys every declaration by the same path as the evaluation
// pass (index.go), so the two merge.
package main

import (
	"fmt"
	"strings"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/cue/literal"
	"cuelang.org/go/cue/token"
)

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
