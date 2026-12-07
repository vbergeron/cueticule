// The index subcommand walks a directory of CUE files belonging to one
// package and writes an index of every declaration with its file:line
// location, as CUE.
//
// The output is a nested tree mirroring the KB (definitions, fields,
// patterns, lets), preceded by its own schema (#Index, #Node, ...). The index
// is therefore a valid, self-described CUE package: it can be vetted against
// its schema, queried with "cueticule query", and indexed again.
//
// The index is built from syntax only (no evaluation), so it is fast and still
// works on files that do not evaluate cleanly.
package main

import (
	"bufio"
	_ "embed"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/cue/literal"
	"cuelang.org/go/cue/parser"
	"cuelang.org/go/cue/token"
)

const maxSummary = 80

// Kinds of path segments and of rows.
const (
	kField   = "field"
	kDef     = "def"
	kPattern = "pattern"
	kLet     = "let"
	kRef     = "ref"
	kImport  = "import"
)

// seg is one step of a path, with the kind of declaration that introduces it.
type seg struct {
	name string
	kind string
}

// row is one indexed declaration.
type row struct {
	kind       string
	path       []seg
	loc        string
	value      string   // one-line summary of the value
	constraint string   // "optional" or "required"
	embeds     []string // defs only
	target     string   // refs only
	alias      string   // imports only
	importPath string   // imports only
}

type parsed struct {
	rel string
	f   *ast.File
}

func runIndex(args []string) {
	fs := flag.NewFlagSet("index", flag.ExitOnError)
	pkg := fs.String("pkg", "", "package to index (default: the only package found)")
	out := fs.String("o", "", "output file (default: stdout)")
	cuePkg := fs.String("cuepkg", "kbindex", "package name of the generated CUE file")
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: cueticule index [-pkg name] [-cuepkg name] [-o file] <dir>\n")
		fs.PrintDefaults()
	}
	fs.Parse(args)
	if fs.NArg() != 1 {
		fs.Usage()
		os.Exit(2)
	}

	target, pfiles, err := load(fs.Arg(0), *pkg)
	if err != nil {
		fatal(err)
	}

	ix := &indexer{}
	var files []string
	for _, p := range pfiles {
		ix.rel = p.rel
		ix.file(p.f)
		files = append(files, p.rel)
	}

	var dst io.Writer = os.Stdout
	if *out != "" {
		fh, err := os.Create(*out)
		if err != nil {
			fatal(err)
		}
		defer fh.Close()
		dst = fh
	}
	w := bufio.NewWriter(dst)
	if err := writeCUE(w, *cuePkg, target, files, ix.rows); err != nil {
		fatal(err)
	}
	if err := w.Flush(); err != nil {
		fatal(err)
	}
}

// load parses all .cue files under root and returns those of the chosen package.
// root may also be a single .cue file.
func load(root, pkg string) (string, []parsed, error) {
	paths, err := collect(root)
	if fi, statErr := os.Stat(root); statErr == nil && !fi.IsDir() {
		root = filepath.Dir(root)
	}
	if err != nil {
		return "", nil, err
	}
	byPkg := map[string][]parsed{}
	for _, path := range paths {
		f, err := parser.ParseFile(path, nil)
		if err != nil {
			fmt.Fprintf(os.Stderr, "warning: %s: %v\n", path, err)
			if f == nil {
				continue // nothing usable; partial ASTs are still indexed
			}
		}
		rel, _ := filepath.Rel(root, path)
		byPkg[f.PackageName()] = append(byPkg[f.PackageName()], parsed{filepath.ToSlash(rel), f})
	}
	if pkg == "" {
		if len(byPkg) != 1 {
			names := make([]string, 0, len(byPkg))
			for n := range byPkg {
				names = append(names, strconv.Quote(n))
			}
			sort.Strings(names)
			return "", nil, fmt.Errorf("found packages %s; choose one with -pkg", strings.Join(names, ", "))
		}
		for n := range byPkg {
			pkg = n
		}
	}
	pfiles, ok := byPkg[pkg]
	if !ok {
		return "", nil, fmt.Errorf("no files for package %q", pkg)
	}
	return pkg, pfiles, nil
}

// collect returns all .cue files under root, sorted, skipping cue.mod and
// directories starting with "." or "_" (which CUE also ignores).
func collect(root string) ([]string, error) {
	if fi, err := os.Stat(root); err == nil && !fi.IsDir() {
		return []string{root}, nil
	}
	var files []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if path != root && (name == "cue.mod" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(name, ".cue") {
			files = append(files, path)
		}
		return nil
	})
	sort.Strings(files)
	return files, err
}

// ---------------------------------------------------------------------------
// Indexing: syntax tree → rows

type indexer struct {
	rel  string // current file, relative to root
	rows []row
}

func (ix *indexer) add(r row) { ix.rows = append(ix.rows, r) }

func (ix *indexer) loc(p token.Pos) string { return fmt.Sprintf("%s:%d", ix.rel, p.Line()) }

func (ix *indexer) file(f *ast.File) {
	for spec := range f.ImportSpecs() {
		path, _ := literal.Unquote(spec.Path.Value)
		r := row{kind: kImport, importPath: path, loc: ix.loc(spec.Pos())}
		if spec.Name != nil {
			r.alias = spec.Name.Name
		}
		ix.add(r)
	}
	ix.decls(nil, f.Decls)
}

// decls indexes the declarations of a struct located at path.
func (ix *indexer) decls(path []seg, decls []ast.Decl) {
	for _, d := range decls {
		switch d := d.(type) {
		case *ast.Field:
			ix.field(path, d)
		case *ast.EmbedDecl:
			ix.refs(path, d.Expr)
			for _, s := range structsOf(d.Expr) {
				ix.decls(path, s.Elts)
			}
		case *ast.Comprehension:
			for _, c := range d.Clauses {
				ix.refs(path, c)
			}
			for _, s := range structsOf(d.Value) {
				ix.decls(path, s.Elts)
			}
		case *ast.LetClause:
			sub := extend(path, seg{d.Ident.Name, kLet})
			ix.add(row{kind: kLet, path: sub, loc: ix.loc(d.Pos()), value: summarize(d.Expr)})
			ix.refs(sub, d.Expr)
		}
	}
}

func (ix *indexer) field(path []seg, f *ast.Field) {
	label, pattern := labelString(f.Label)
	kind := kField
	switch {
	case pattern:
		kind = kPattern
	case isDef(label):
		kind = kDef
	}
	sub := extend(path, seg{label, kind})

	switch {
	case kind == kPattern:
		ix.add(row{kind: kPattern, path: sub, loc: ix.loc(f.Pos()), value: summarize(f.Value)})
	case kind == kDef:
		loc := fmt.Sprintf("%s:%d-%d", ix.rel, f.Pos().Line(), f.End().Line())
		ix.add(row{kind: kDef, path: sub, loc: loc, embeds: embedsOf(f.Value)})
	case isShorthand(f.Value):
		// a: b: c: 1 — only the leaf gets a row; intermediate levels are noise.
	default:
		r := row{kind: kField, path: sub, loc: ix.loc(f.Pos()), value: summarize(f.Value)}
		switch f.Constraint {
		case token.OPTION:
			r.constraint = "optional"
		case token.NOT:
			r.constraint = "required"
		}
		ix.add(r)
	}

	ix.refs(sub, f.Value)
	for _, s := range structsOf(f.Value) {
		ix.decls(sub, s.Elts)
	}
}

// refs adds a ref row for every definition referenced in n, without
// descending into struct literals (those are indexed by their own fields).
func (ix *indexer) refs(path []seg, n ast.Node) {
	seen := map[string]bool{}
	ast.Walk(n, func(n ast.Node) bool {
		if _, ok := n.(*ast.StructLit); ok {
			return false
		}
		if e, ok := n.(ast.Expr); ok {
			if name := refName(e); name != "" {
				if !seen[name] {
					seen[name] = true
					ix.add(row{kind: kRef, path: path, loc: ix.loc(n.Pos()), target: name})
				}
				return false
			}
		}
		return true
	}, nil)
}

// embedsOf lists the definitions a definition is built from: references
// unified with & at the top level, and embedded references in its struct.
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

// refName returns "#Def" or "pkg.#Def" if e is a reference to a definition.
func refName(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.Ident:
		if isDef(e.Name) {
			return e.Name
		}
	case *ast.SelectorExpr:
		if sel, ok := e.Sel.(*ast.Ident); ok && isDef(sel.Name) {
			if x, ok := e.X.(*ast.Ident); ok {
				return x.Name + "." + sel.Name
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

// labelString returns a printable label and whether it is a pattern
// constraint ([string]: ...).
func labelString(l ast.Label) (string, bool) {
	switch l := l.(type) {
	case *ast.Ident:
		return l.Name, false
	case *ast.BasicLit:
		if s, err := literal.Unquote(l.Value); err == nil {
			return s, false // the label itself; output quotes it if needed
		}
		return l.Value, false
	case *ast.ListLit:
		if len(l.Elts) == 1 {
			return "[" + summarize(l.Elts[0]) + "]", true
		}
		return "[…]", true
	case *ast.ParenExpr:
		return "(" + summarize(l.X) + ")", false
	case *ast.Interpolation:
		return "(" + summarize(l) + ")", false
	case *ast.Alias:
		if e, ok := l.Expr.(ast.Label); ok {
			return labelString(e)
		}
	}
	return "?", false
}

// isShorthand reports whether v is the implicit struct of "a: b: ..." syntax.
func isShorthand(v ast.Expr) bool {
	s, ok := v.(*ast.StructLit)
	return ok && !s.Lbrace.IsValid()
}

func isDef(name string) bool {
	return strings.HasPrefix(name, "#") || strings.HasPrefix(name, "_#")
}

func extend(path []seg, s seg) []seg {
	return append(append([]seg(nil), path...), s)
}

// ---------------------------------------------------------------------------
// CUE output: a tree of nodes, keyed by label as written in the KB.

//go:embed schema.cue
var schema string

type node struct {
	kind   string
	sites  []site
	embeds []string
	refs   []ref
	order  []string // child labels, in first-seen order
	kids   map[string]*node
}

type site struct{ loc, value, constraint string }
type ref struct{ target, loc string }

func (n *node) child(s seg) *node {
	if n.kids == nil {
		n.kids = map[string]*node{}
	}
	c, ok := n.kids[s.name]
	if !ok {
		c = &node{kind: s.kind}
		n.kids[s.name] = c
		n.order = append(n.order, s.name)
	}
	return c
}

func buildTree(rows []row) (*node, []row) {
	root := &node{kind: "package"}
	var imports []row
	for _, r := range rows {
		if r.kind == kImport {
			imports = append(imports, r)
			continue
		}
		n := root
		for _, s := range r.path {
			n = n.child(s)
		}
		switch r.kind {
		case kRef:
			n.refs = append(n.refs, ref{r.target, r.loc})
		default:
			n.sites = append(n.sites, site{r.loc, r.value, r.constraint})
			for _, e := range r.embeds {
				if !contains(n.embeds, e) {
					n.embeds = append(n.embeds, e)
				}
			}
		}
	}
	return root, imports
}

func writeCUE(w io.Writer, cuePkg, kbPkg string, files []string, rows []row) error {
	f, err := parser.ParseFile("schema.cue", schema, parser.ParseComments)
	if err != nil {
		return fmt.Errorf("embedded schema: %v", err)
	}
	if cuePkg != "kbindex" {
		for _, d := range f.Decls {
			if p, ok := d.(*ast.Package); ok {
				p.Name = ast.NewIdent(cuePkg)
			}
		}
	}

	tree, imports := buildTree(rows)

	fileList := make([]ast.Expr, len(files))
	for i, s := range files {
		fileList[i] = ast.NewString(s)
	}
	data := []any{
		"package", ast.NewString(kbPkg),
		"files", ast.NewList(fileList...),
	}
	if len(imports) > 0 {
		var list []ast.Expr
		for _, r := range imports {
			fields := []any{"path", ast.NewString(r.importPath), "loc", ast.NewString(r.loc)}
			if r.alias != "" {
				fields = append(fields, "alias", ast.NewString(r.alias))
			}
			list = append(list, ast.NewStruct(fields...))
		}
		data = append(data, "imports", ast.NewList(list...))
	}
	data = append(data, "root", nodeExpr(tree))

	index := &ast.Field{
		Label: ast.NewIdent("index"),
		Value: ast.NewBinExpr(token.AND, ast.NewIdent("#Index"), ast.NewStruct(data...)),
	}
	ast.AddComment(index, &ast.CommentGroup{Doc: true, List: []*ast.Comment{
		{Text: "// index is the data: the KB tree, validated against #Index above."},
	}})
	f.Decls = append(f.Decls, index)

	b, err := format.Node(f, format.Simplify())
	if err != nil {
		return err
	}
	_, err = w.Write(b)
	return err
}

func nodeExpr(n *node) ast.Expr {
	fields := []any{"kind", ast.NewString(n.kind)}
	if len(n.sites) > 0 {
		var list []ast.Expr
		for _, s := range n.sites {
			sf := []any{"loc", ast.NewString(s.loc)}
			if s.value != "" {
				sf = append(sf, "value", ast.NewString(s.value))
			}
			if s.constraint != "" {
				sf = append(sf, "constraint", ast.NewString(s.constraint))
			}
			list = append(list, ast.NewStruct(sf...))
		}
		fields = append(fields, "sites", ast.NewList(list...))
	}
	if len(n.embeds) > 0 {
		var list []ast.Expr
		for _, e := range n.embeds {
			list = append(list, ast.NewString(e))
		}
		fields = append(fields, "embeds", ast.NewList(list...))
	}
	if len(n.refs) > 0 {
		var list []ast.Expr
		for _, r := range n.refs {
			list = append(list, ast.NewStruct("target", ast.NewString(r.target), "loc", ast.NewString(r.loc)))
		}
		fields = append(fields, "refs", ast.NewList(list...))
	}
	if len(n.order) > 0 {
		var kids []any
		for _, name := range n.order {
			kids = append(kids, &ast.Field{Label: dataLabel(name), Value: nodeExpr(n.kids[name])})
		}
		fields = append(fields, "fields", ast.NewStruct(kids...))
	}
	return ast.NewStruct(fields...)
}

// dataLabel turns a KB label into a regular (non-definition, non-hidden)
// field label of the index, quoting it whenever a bare identifier would
// change its meaning.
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

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}
