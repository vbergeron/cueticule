// Syntax pass of the index: where each path of the KB is declared.
//
// The walk reads the syntax trees only, so it works on files that do not
// evaluate. It keys every declaration by the same path the evaluation pass
// uses, so the two can be merged.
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

func isDef(name string) bool {
	return strings.HasPrefix(name, "#") || strings.HasPrefix(name, "_#")
}

func extend(path []string, s string) []string {
	return append(append([]string(nil), path...), s)
}

func key(segs []string) string { return strings.Join(segs, ".") }

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}
