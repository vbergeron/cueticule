package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/parser"
)

const kbDir = "testdata/kb"

// indexText runs the index subcommand's pipeline on the KB at dir.
func indexText(t *testing.T, dir string) string {
	t.Helper()
	kf, err := loadKB(dir, kbOpts{})
	if err != nil {
		t.Fatal(err)
	}
	return buildIndex(kf, 0).cue("kbindex")
}

// writeKB writes a KB made of the given files into a temporary directory.
func writeKB(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, src := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func containsAll(t *testing.T, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("output does not contain %s\n%s", w, got)
		}
	}
}

// The index must be concrete data that satisfies its own embedded schema.
func TestIndexSatisfiesItsSchema(t *testing.T) {
	v := cuecontext.New().CompileString(indexText(t, kbDir))
	if err := v.Validate(cue.Concrete(true)); err != nil {
		t.Fatal(errors.Details(err, nil))
	}
}

// The index describes the shape of the KB: these are the lines an agent
// reads and greps.
func TestIndexShape(t *testing.T) {
	containsAll(t, indexText(t, kbDir),
		// the fields of a pattern are merged, with their types counted
		`"services.[string].[string]": {kind: "struct", count: 2, keys: ["db", "web"], is: {"#ReplicatedDB": 1, "#WebApp": 1}, pattern: {match: "string", alias: "Name"}, files: ["svc/base.cue", "svc/pay.cue", "svc/prod.cue"]}`,
		// values that differ give examples; a lower count means "not in all"
		`"services.[string].[string].replicas": {kind: "int", count: 2, examples: [3, 2]}`,
		`"services.[string].[string].volume": {kind: "string", count: 1, value: "pay-data"}`,
		// the fields a comprehension generates are merged under its label
		`"monitors.(\\(team)-\\(k))": {kind: "struct", count: 2, keys: ["pay-db", "pay-web"], files: ["svc/prod.cue"]}`,
		// defaults and optional fields
		`"team": {kind: "string", value: "platform", type: "string | *\"platform\"", optional: true, in: ["svc"]}`,
		// the taxonomy, both ways, and where each type is used
		`"#Stateless": {files: ["base.cue"], embeds: ["#Workload"], embeddedBy: ["#WebApp", "#ReplicatedDB"], fields: {"name": "string", "replicas": "int & >=2"}, usedAt: {"services.[string].[string]": 2}}`,
	)
}

// Only structs carry files: the inverted index of the KB's files.
func TestIndexFilesOnStructsOnly(t *testing.T) {
	for _, line := range strings.Split(indexText(t, kbDir), "\n") {
		if strings.Contains(line, "files: [") && strings.Contains(line, "kind: ") &&
			!strings.Contains(line, `kind: "struct"`) {
			t.Errorf("a non-struct entry has files: %s", line)
		}
	}
}

func TestIndexShapes(t *testing.T) {
	got := indexText(t, "testdata/shapes")
	containsAll(t, got,
		// a type given through a pattern applies to each of its fields
		`"apps.[string]": {kind: "struct", count: 2, keys: ["web", "api"], is: ["#App"], pattern: {match: "string", alias: "N"}, files: ["shapes.cue"]}`,
		`usedAt: {"apps.[string]": 2, "workers.[string]": 1, "jobs.[string]": 1}`,
		// each field goes to the pattern that its name matches
		`"x.[=~\"^a\"]": {kind: "struct", keys: ["alpha"]`,
		`"x.[=~\"^b\"]": {kind: "struct", keys: ["beta"]`,
		// similar structs are merged without a pattern
		`"envs.[string]": {kind: "struct", count: 3, keys: ["dev", "staging", "prod"], inferred: true, files: ["shapes.cue"]}`,
		`"envs.[string].backup": {kind: "bool", count: 1, value: true`,
		// different structs stay apart
		`"config.db.host": {kind: "string", value: "db.local"`,
		// a disjunction of definitions: each path is the type its value fits
		`"task": {kind: "struct", is: ["#Job"], oneOf: ["#App", "#Job"], files: ["shapes.cue"]}`,
		`"workers.[string]": {kind: "struct", count: 3, keys: ["front", "backup", "report"], is: {"#Job": 2, "#App": 1}, oneOf: ["#App", "#Job"], pattern: {match: "string", alias: "N"}, files: ["shapes.cue"]}`,
		`"#Job": {files: ["shapes.cue"], fields: {"name": "string", "schedule": "string"}, usedAt: {"task": 1, "workers.[string]": 2, "jobs.[string]": 1}}`,
		`"config.cache.ttlSeconds": {kind: "int", value: 60`,
	)
}

// A definition that is a disjunction: its paths are typed with the branch
// that their value fits.
func TestIndexDefinitionDisjunction(t *testing.T) {
	containsAll(t, indexText(t, "testdata/shapes"),
		`"#Any": {files: ["shapes.cue"], oneOf: ["#App", "#Job"], usedAt: {"jobs.[string]": 2}}`,
		`"jobs.[string]": {kind: "struct", count: 2, keys: ["nightly", "site"], is: {"#Any": 2, "#Job": 1, "#App": 1}`,
	)
}

// Patterns and the values computed from their labels are objects.
func TestIndexPatternAliases(t *testing.T) {
	containsAll(t, indexText(t, kbDir),
		`pattern: {match: "string", alias: "Name"}`,
		`"services.[string].[string].name": {kind: "string", count: 2, examples: ["db", "web"], label: {alias: "Name", pattern: "services.[string].[string]"}}`,
	)
	got := indexText(t, "testdata/shapes")
	containsAll(t, got,
		`"x.[=~\"^a\"]": {kind: "struct", keys: ["alpha"], pattern: {match: "=~\"^a\""}`,
		// the value is an expression of the alias
		`"queues.[string].id": {kind: "string", value: "queue-orders", label: {alias: "Q", pattern: "queues.[string]", expr: "\"queue-\\(Q)\""}}`,
	)
	// an inferred entry is not a pattern of the KB
	for _, line := range strings.Split(got, "\n") {
		if strings.Contains(line, "inferred: true") && strings.Contains(line, "pattern:") {
			t.Errorf("an inferred entry has a pattern: %s", line)
		}
	}
}

// The elements of a list merge into one [int] entry.
func TestIndexLists(t *testing.T) {
	got := indexText(t, "testdata/shapes")
	containsAll(t, got,
		// typed by its element type
		`"routes.[int]": {kind: "struct", count: 2, is: ["#Route"], files: ["lists.cue"]}`,
		`usedAt: {"routes.[int]": 2}`,
		// no element type: the elements still merge, with a field in one only
		`"admins.[int]": {kind: "struct", count: 2, files: ["lists.cue"]}`,
		`"admins.[int].oncall": {kind: "bool", count: 1, value: true}`,
		// a list of lists
		`"matrix.[int].[int]": {kind: "struct", count: 3, files: ["lists.cue"]}`,
		// a list of scalars keeps its value
		`"tags": {kind: "list", value: ["a", "b", "c"]}`,
		// lists under a pattern merge across its fields
		`"teams.[string].members.[int]": {kind: "struct", count: 3, files: ["lists.cue"]}`,
	)
	if strings.Contains(got, `"tags.[int]"`) {
		t.Errorf("a list of scalars has an [int] entry:\n%s", got)
	}
	if strings.Contains(got, `"routes": {kind: "list", type:`) {
		t.Errorf("a list has a type string:\n%s", got)
	}
}

// render writes a value on one line, with the structs elided at any depth.
func TestRender(t *testing.T) {
	for src, want := range map[string]string{
		`[...{path: string, to: string}]`:   `[...{…}]`,
		`[{a: 1}, {b: 2}] & [...{a?: int}]`: `[{…}, {…}] & [...{…}]`,
		`strings.ToUpper(x)`:                `strings.ToUpper(x)`,
		`#A & {x: 1} | *#B`:                 `#A & {…} | *#B`,
		`a.b[0]`:                            `a.b[0]`,
	} {
		e, err := parser.ParseExpr("test", src)
		if err != nil {
			t.Fatal(err)
		}
		if got := summarize(e); got != want {
			t.Errorf("summarize(%s) = %q, want %q", src, got, want)
		}
	}
}

// disjunctsOf finds the definitions of a disjunction in its usual forms.
func TestDisjunctsOf(t *testing.T) {
	for src, want := range map[string]string{
		`#A | #B`:              "#A #B",
		`*#A | #B`:             "#A #B",
		`(#A | #B) & {x: 1}`:   "#A #B",
		`#A & {x: 1} | #B`:     "#A #B",
		`#A | #B | pkg.#C`:     "#A #B pkg.#C",
		`#A & {x: 1}`:          "",
		`{a: #A | #B}`:         "",
		`string | *"platform"`: "",
	} {
		e, err := parser.ParseExpr("test", src)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(disjunctsOf(e), " "); got != want {
			t.Errorf("disjunctsOf(%s) = %q, want %q", src, got, want)
		}
	}
}

// The same KB gives the same index, byte for byte.
func TestIndexIsStable(t *testing.T) {
	for _, dir := range []string{kbDir, "testdata/shapes"} {
		first := indexText(t, dir)
		for i := 0; i < 5; i++ {
			if indexText(t, dir) != first {
				t.Fatalf("%s: the index changed between two runs", dir)
			}
		}
	}
}

// Many paths with the same shape take one entry each, not one per path.
func TestIndexSize(t *testing.T) {
	files := map[string]string{"base.cue": "package kb\n#S: {name: string, replicas: int}\nservices: [string]: [N=string]: #S & {name: N}\n"}
	for team := 0; team < 20; team++ {
		var b strings.Builder
		b.WriteString("package kb\n")
		for svc := 0; svc < 25; svc++ {
			fmt.Fprintf(&b, "services: team%d: svc%d: replicas: %d\n", team, svc, 1+svc%3)
		}
		files[fmt.Sprintf("team%d.cue", team)] = b.String()
	}
	got := indexText(t, writeKB(t, files))
	// the type of the inner pattern reaches the 500 services
	containsAll(t, got, `"services.[string].[string]": {kind: "struct", count: 500, keys: ["svc0", `, `is: ["#S"]`)
	// services, its two levels of patterns, name and replicas
	if n := strings.Count(got, "\n\t\"services"); n != 5 {
		t.Errorf("%d entries under services, want 5:\n%s", n, got)
	}
}

// A quoted label is a regular field, even if it starts with #.
func TestIndexQuotedLabel(t *testing.T) {
	dir := writeKB(t, map[string]string{"a.cue": "package kb\n\"#A\": 1\n#A: {x: 1}\n"})
	containsAll(t, indexText(t, dir),
		`"\"#A\"": {kind: "int", value: 1}`,
		`"#A": {files: ["a.cue"], fields: {"x": "1"}}`,
	)
}

// A KB that does not evaluate is still indexed from its syntax.
func TestIndexBrokenKB(t *testing.T) {
	dir := writeKB(t, map[string]string{
		"a.cue": "package kb\nx: y: 1\n",
		"b.cue": "package kb\nx: y: 2\n",
	})
	got := indexText(t, dir)
	containsAll(t, got,
		`errors: [`, `conflicting values`,
		`"x": {files: ["a.cue", "b.cue"]}`, `"x.y": {}`,
	)
	if v := cuecontext.New().CompileString(got); v.Validate(cue.Concrete(true)) != nil {
		t.Errorf("index of a broken KB is not valid: %v", v.Validate())
	}
}

const modDir = "testdata/mod"

// A KB in a CUE module: its imports resolve, the package at the top is
// chosen, and build attributes follow the tags.
func TestIndexModule(t *testing.T) {
	got := indexText(t, modDir)
	containsAll(t, got,
		`imports: {`+"\n\t"+`"example.com/kb/lib": ["base.cue"]`,
		`excluded: ["svc/prod.cue"]`,
		`"services.[string]": {kind: "struct", count: 2, keys: ["api", "web"], is: ["#Service"]`,
		`"env": {kind: "string", value: "dev", type: "*\"dev\" | \"prod\""}`,
	)
	if strings.Contains(got, "errors:") {
		t.Errorf("the module does not evaluate:\n%s", got)
	}

	kf, err := loadKB(modDir, kbOpts{tags: []string{"prod", "env=prod"}})
	if err != nil {
		t.Fatal(err)
	}
	got = buildIndex(kf, 0).cue("kbindex")
	containsAll(t, got,
		`keys: ["api", "batch", "web"]`,
		`"env": {kind: "string", value: "prod"}`,
	)
	if strings.Contains(got, "excluded:") {
		t.Errorf("prod.cue is excluded with the prod tag:\n%s", got)
	}
}

// query follows the tags too: @tag sets a value and @if adds a file.
func TestQueryTags(t *testing.T) {
	for _, tt := range []struct {
		tags []string
		want string
	}{{nil, `env: "dev"`}, {[]string{"env=prod"}, `env: "prod"`}} {
		out, code, msg := query(modDir, kbOpts{tags: tt.tags}, "", `env: _`)
		if code != 0 || strings.TrimSpace(out) != tt.want {
			t.Errorf("tags %v: exit %d, got %q, want %q: %s", tt.tags, code, out, tt.want, msg)
		}
	}
	out, _, _ := query(modDir, kbOpts{tags: []string{"prod"}}, "", `services: batch: port: _`)
	if !strings.Contains(out, "9000") {
		t.Errorf("prod.cue is not read with the prod tag: %q", out)
	}
}

// Without a module, an import that is not in the standard library is an
// error of the index, not a crash.
func TestIndexUnresolvedImport(t *testing.T) {
	dir := writeKB(t, map[string]string{
		"a.cue": "package kb\nimport \"example.com/lib\"\nx: lib.y\n",
	})
	containsAll(t, indexText(t, dir), `errors: [`, `"x": {}`)
}

// Like CUE, each folder is an instance with the files of its parents. The
// index merges them and says, with in, which instances have a path.
func TestIndexInstances(t *testing.T) {
	got := indexText(t, "testdata/envs")
	containsAll(t, got,
		"instances: {\n\t\".\": {files: [\"base.cue\"]}\n\t\"dev\": {files: [\"dev/dev.cue\"]}\n\t\"prod\": {files: [\"prod/prod.cue\"]}\n}",
		`"#Svc": {files: ["base.cue"], fields:`,
		`"#Paged": {files: ["prod/prod.cue"], in: ["prod"],`,
		`"services": {kind: "struct", files: ["base.cue", "dev/dev.cue", "prod/prod.cue"]}`,
		`"services.[string]": {kind: "struct", count: 2, keys: ["api", "web"], is: ["#Svc"], pattern: {match: "string", alias: "N"}, files: ["base.cue", "dev/dev.cue", "prod/prod.cue"], in: ["dev", "prod"]}`,
		// the instances give api different values
		`"services.[string].replicas": {kind: "int", count: 2, examples: [1, 3, 2]}`,
		`"debug": {kind: "bool", value: true, in: ["dev"]}`,
	)
	if strings.Contains(got, "errors:") || strings.Contains(got, "layout:") {
		t.Errorf("unexpected errors or layout:\n%s", got)
	}
}

// In a module, a folder below the module root also gets the files of the
// package in its parent folders.
func TestIndexModuleParents(t *testing.T) {
	containsAll(t, indexText(t, modDir+"/svc"),
		`"#Service": {files: ["../base.cue"]`,
		`"services.[string]": {kind: "struct", count: 2, keys: ["api", "web"], is: ["#Service"]`,
	)
}

// A KB that uses the types of a sibling folder evaluates with -merge only.
func TestIndexMerge(t *testing.T) {
	containsAll(t, indexText(t, "testdata/merged"),
		`"instance data: v: reference \"#T\" not found (data/data.cue:3)"`,
		`"#T": {files: ["types/types.cue"], in: ["types"]`,
	)
	kf, err := loadKB("testdata/merged", kbOpts{merge: true})
	if err != nil {
		t.Fatal(err)
	}
	got := buildIndex(kf, 0).cue("kbindex")
	containsAll(t, got, `layout: "merged"`, `"v.x": {kind: "int", value: 1}`)
	if strings.Contains(got, "errors:") || strings.Contains(got, "instances:") {
		t.Errorf("the merged KB has errors or instances:\n%s", got)
	}
}

// An index written inside the KB is skipped by the next run.
func TestIndexSkipsGenerated(t *testing.T) {
	dir := writeKB(t, map[string]string{"a.cue": "package kb\nx: 1\n"})
	first := indexText(t, dir)
	if err := os.WriteFile(filepath.Join(dir, "kbindex.cue"), []byte(first), 0o644); err != nil {
		t.Fatal(err)
	}
	if second := indexText(t, dir); second != first {
		t.Errorf("the index changed after writing it into the KB:\n%s", second)
	}
}

// The index is itself a CUE package: query works on it.
func TestQueryIndex(t *testing.T) {
	file := filepath.Join(writeKB(t, map[string]string{"kbindex.cue": indexText(t, kbDir)}), "kbindex.cue")
	for term, want := range map[string]string{
		`defs: "#ReplicatedDB": embeds: _`:  `["#Database", "#Stateless"]`,
		`defs: "#Workload": usedAt: _`:      `"services.[string].[string]": 2`,
		`paths: [=~"\\.volume$"]: value: _`: `"services.[string].[string].volume": value: "pay-data"`,
	} {
		out, code, msg := query(file, kbOpts{}, "", term)
		if code != 0 {
			t.Fatalf("%s: exit %d: %s", term, code, msg)
		}
		containsAll(t, out, want)
	}

	// A pattern lists only the entries that have the field asked for.
	out, _, _ := query(file, kbOpts{}, "", `paths: [=~"^services\\."]: is: _`)
	containsAll(t, out, `"services.[string].[string]": is: {`)
	if strings.Contains(out, "is: []") {
		t.Errorf("entries without is are listed:\n%s", out)
	}
}

func TestQuery(t *testing.T) {
	tests := []struct {
		name string
		term string
		code int
		want []string // substrings of stdout (code 0) or stderr (otherwise)
	}{{
		name: "effective value",
		term: `services: pay: db: replicas: _`,
		want: []string{"services: pay: db: replicas: 3"},
	}, {
		name: "conflict reports both sides",
		term: `services: pay: db: replicas: 1`,
		code: 1,
		want: []string{"conflicting values 1 and 3", "svc/pay.cue:4", "query:1"},
	}, {
		name: "pattern fans out",
		term: `services: pay: [string]: replicas: _`,
		want: []string{"db: replicas: 3", "web: replicas: 2"},
	}, {
		name: "regular expression pattern filters",
		term: `monitors: [=~"-db$"]: target: _`,
		want: []string{`"pay-db": target: "db"`},
	}, {
		name: "definition is expanded",
		term: `#Database: _`,
		want: []string{"port:", "5432", "volume:"},
	}, {
		name: "comprehension is evaluated",
		term: `monitors: _`,
		want: []string{`"pay-db": target:`, `"db"`},
	}, {
		name: "path absent from KB is marked",
		term: `nope: _`,
		want: []string{"nope: _ // not in KB\n"},
	}, {
		name: "path that a pattern of the KB allows is marked",
		term: `services: pay: cache: _`,
		want: []string{"// not in KB; a pattern of the KB allows it"},
	}, {
		name: "optional field counts as present",
		term: `team: _`,
		want: []string{`team: "platform"`},
	}, {
		name: "KB definitions are in scope",
		term: `services: pay: web: #Stateful`,
		code: 1,
		want: []string{"port: field not allowed"},
	}, {
		name: "bad term",
		term: `services: pay: (`,
		code: 2,
	}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, code, msg := query(kbDir, kbOpts{}, "", tt.term)
			if code != tt.code {
				t.Fatalf("exit %d, want %d\nstdout: %s\nstderr: %s", code, tt.code, out, msg)
			}
			got := out
			if code != 0 {
				got = msg
			}
			containsAll(t, got, tt.want...)
		})
	}
	t.Run("regular expression pattern excludes", func(t *testing.T) {
		out, _, _ := query(kbDir, kbOpts{}, "", `monitors: [=~"-db$"]: target: _`)
		if strings.Contains(out, "pay-web") {
			t.Errorf("pay-web matched =~\"-db$\":\n%s", out)
		}
	})
}

func TestSelectQuery(t *testing.T) {
	tests := []struct {
		name string
		term string
		code int
		want []string // substrings of stdout (code 0) or stderr (otherwise)
		not  []string // substrings that stdout must not have
	}{{
		name: "pattern filters by value",
		term: `services: [string]: [string]: port: 5432`,
		want: []string{"services: pay: db: port: 5432"},
		not:  []string{"web"},
	}, {
		name: "definition is an open type",
		term: `services: [string]: [string]: #Stateless`,
		want: []string{"db: {", "web: {", `volume:   "pay-data"`},
	}, {
		name: "a missing field of the type does not match",
		term: `services: [string]: [string]: #Stateful`,
		want: []string{"services: pay: db: {"},
		not:  []string{"web"},
	}, {
		name: "regular fields must match",
		term: `services: pay: db: replicas: >5`,
		code: 1,
		want: []string{"no part of the KB matches"},
	}, {
		name: "missing path",
		term: `services: nope: _`,
		code: 1,
	}, {
		name: "nested pattern keeps entries with a match",
		term: `services: [string]: [string]: replicas: 2`,
		want: []string{"services: pay: web: replicas: 2"},
		not:  []string{"db"},
	}, {
		name: "unknown reference",
		term: `services: [string]: [string]: #Nope`,
		code: 2,
		want: []string{`"#Nope" not found`},
	}, {
		name: "bad term",
		term: `services: (`,
		code: 2,
	}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, code, msg := selectQuery(kbDir, kbOpts{}, "", tt.term)
			if code != tt.code {
				t.Fatalf("exit %d, want %d\nstdout: %s\nstderr: %s", code, tt.code, out, msg)
			}
			got := out
			if code != 0 {
				got = msg
			}
			containsAll(t, got, tt.want...)
			for _, n := range tt.not {
				if strings.Contains(out, n) {
					t.Errorf("stdout has %q:\n%s", n, out)
				}
			}
		})
	}

	// On the index: list the entries of one kind.
	file := filepath.Join(t.TempDir(), "kbindex.cue")
	if err := os.WriteFile(file, []byte(indexText(t, kbDir)), 0o644); err != nil {
		t.Fatal(err)
	}
	out, code, msg := selectQuery(file, kbOpts{}, "", `paths: [string]: kind: "int"`)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, msg)
	}
	containsAll(t, out, `"services.[string].[string].port": kind: "int"`)
	if strings.Contains(out, `"struct"`) {
		t.Errorf("struct entries are selected:\n%s", out)
	}
}

// query runs on the instances that have the paths of the term. Answers
// that differ get a header each.
func TestQueryInstances(t *testing.T) {
	const dir = "testdata/envs"
	tests := []struct {
		name  string
		in    string
		sel   bool
		term  string
		code  int
		want  []string // substrings of stdout (code 0) or stderr (otherwise)
		exact string   // the whole stdout, if set
	}{{
		name:  "one instance has the path",
		term:  `services: web: replicas: _`,
		exact: "services: web: replicas: 2\n",
	}, {
		name: "instances differ",
		term: `services: api: replicas: _`,
		want: []string{"// instance: dev\nservices: api: replicas: 1", "// instance: prod\nservices: api: replicas: 3"},
	}, {
		name:  "instances agree",
		term:  `#Svc: name: _`,
		exact: "#Svc: name: string\n",
	}, {
		name: "a conflict in one instance fails",
		term: `services: api: replicas: 3`,
		code: 1,
		want: []string{"instance dev: services.api.replicas: conflicting values"},
	}, {
		name:  "choose the instance",
		in:    "prod",
		term:  `services: api: replicas: 3`,
		exact: "services: api: replicas: 3\n",
	}, {
		name: "unknown instance",
		in:   "nope",
		term: `_`,
		code: 1,
		want: []string{`no instance "nope"; the instances are [".", "dev", "prod"]`},
	}, {
		name: "select keeps the instances that match",
		sel:  true,
		term: `services: [string]: replicas: >1`,
		want: []string{"// instance: prod\nservices: {"},
	}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			run := query
			if tt.sel {
				run = selectQuery
			}
			out, code, msg := run(dir, kbOpts{}, tt.in, tt.term)
			if code != tt.code {
				t.Fatalf("exit %d, want %d\nstdout: %s\nstderr: %s", code, tt.code, out, msg)
			}
			if tt.exact != "" && out != tt.exact {
				t.Errorf("stdout %q, want %q", out, tt.exact)
			}
			got := out
			if code != 0 {
				got = msg
			}
			containsAll(t, got, tt.want...)
		})
	}
}

func TestQueryMerge(t *testing.T) {
	if _, code, _ := query("testdata/merged", kbOpts{}, "", `v: x: _`); code != 1 {
		t.Errorf("exit %d without -merge, want 1", code)
	}
	out, code, msg := query("testdata/merged", kbOpts{merge: true}, "", `v: x: _`)
	if code != 0 || out != "v: x: 1\n" {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out, msg)
	}
}

// query refuses a KB with a syntax error instead of evaluating part of it.
func TestQueryParseError(t *testing.T) {
	dir := writeKB(t, map[string]string{"a.cue": "package kb\nx: 1 +\n"})
	_, code, msg := query(dir, kbOpts{}, "", `x: _`)
	if code != 1 || !strings.Contains(msg, "does not parse") || !strings.Contains(msg, "(a.cue:2)") {
		t.Errorf("exit %d, stderr %q", code, msg)
	}
}

// TestDefaultKBPath checks that the KB defaults to the current folder.
func TestDefaultKBPath(t *testing.T) {
	abs, err := filepath.Abs(kbDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(abs)
	// Silence the commands' stdout.
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	stdout, stderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = null, null
	defer func() { os.Stdout, os.Stderr = stdout, stderr }()

	cases := []struct {
		name string
		code int
		run  func() int
	}{
		{"query term", 0, func() int { return runQuery([]string{"services: pay: db: replicas: 3"}) }},
		{"query conflict", 1, func() int { return runQuery([]string{"services: pay: db: replicas: 1"}) }},
		{"query dir term", 0, func() int { return runQuery([]string{".", "team: _"}) }},
		{"query dir without term", 2, func() int { return runQuery([]string{"."}) }},
		{"index", 0, func() int { return runIndex([]string{"-depth", "1"}) }},
		{"index two args", 2, func() int { return runIndex([]string{".", "."}) }},
	}
	for _, c := range cases {
		if got := c.run(); got != c.code {
			t.Errorf("%s: exit code %d, want %d", c.name, got, c.code)
		}
	}
}

// loadKB names what is wrong with a KB it cannot load.
func TestLoadKBErrors(t *testing.T) {
	cases := []struct {
		name string
		root string
		o    kbOpts
		want string
	}{
		{"missing", filepath.Join(t.TempDir(), "missing"), kbOpts{}, "no such file"},
		{"empty", t.TempDir(), kbOpts{}, "no .cue files in"},
		{"two packages", writeKB(t, map[string]string{"a.cue": "package a\n", "b.cue": "package b\n"}), kbOpts{}, `found packages "a", "b"; choose one with -pkg`},
		{"unknown package", kbDir, kbOpts{pkg: "nope"}, `no files for package "nope"`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := loadKB(c.root, c.o)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %v, want %q", err, c.want)
			}
		})
	}
	// -pkg picks one of two packages.
	dir := writeKB(t, map[string]string{"a.cue": "package a\nx: 1\n", "b.cue": "package b\ny: 2\n"})
	if out, code, msg := query(dir, kbOpts{pkg: "b"}, "", "y: _"); code != 0 || out != "y: 2\n" {
		t.Errorf("-pkg b: exit %d, out %q: %s", code, out, msg)
	}
}

// A syntax error is reported with its file and line, relative to the KB.
func TestParseErrorLocation(t *testing.T) {
	dir := writeKB(t, map[string]string{"a.cue": "package kb\nx: 1\n", "sub/b.cue": "package kb\n\ny: 1 +\n"})
	ix := buildIndex(mustLoad(t, dir), 0)
	containsAll(t, strings.Join(ix.errors, "\n"), "expected operand, found 'EOF' (sub/b.cue:3)")
}

func mustLoad(t *testing.T, dir string) *kbFiles {
	t.Helper()
	kf, err := loadKB(dir, kbOpts{})
	if err != nil {
		t.Fatal(err)
	}
	return kf
}

// A term that matches no field says so, without failing a query.
func TestQueryNoMatch(t *testing.T) {
	dir := writeKB(t, map[string]string{"a.cue": "package kb\nt: [string]: int\n"})
	if out, code, msg := query(dir, kbOpts{}, "", "t: [string]: _"); code != 0 || out != "" || msg != "cueticule: no field of the KB matches the term\n" {
		t.Errorf("query: exit %d, out %q, msg %q", code, out, msg)
	}
	if out, code, msg := selectQuery(dir, kbOpts{}, "", "t: [string]: _"); code != 1 || out != "" || msg != "cueticule: no part of the KB matches the term\n" {
		t.Errorf("select: exit %d, out %q, msg %q", code, out, msg)
	}
}

// -in all queries every instance; an instance that matches nothing is
// silent when another one matches.
func TestQueryAllInstances(t *testing.T) {
	dir := writeKB(t, map[string]string{
		"base.cue": "package kb\nsvc: {}\n",
		"a/a.cue":  "package kb\nsvc: x: 1\n",
		"b/b.cue":  "package kb\nsvc: y: 2\n",
	})
	out, code, msg := query(dir, kbOpts{}, "all", "svc: [string]: _")
	want := "// instance: a\nsvc: x: 1\n\n// instance: b\nsvc: y: 2\n"
	if code != 0 || out != want || msg != "" {
		t.Errorf("exit %d, msg %q, out:\n%s\nwant:\n%s", code, msg, out, want)
	}
	// Without -in, the instances that have the path of the term answer.
	out, _, _ = query(dir, kbOpts{}, "", "svc: x: _")
	if out != "svc: x: 1\n" {
		t.Errorf("without -in: %q", out)
	}
}

// The syntax and evaluation passes handle every kind of label and value.
func TestIndexLabelsAndValues(t *testing.T) {
	dir := writeKB(t, map[string]string{"a.cue": `package kb
import "strings"
#R: {id!: int, opt?: string}
#Q: {q: 1}
r: #R
s: [N=string]: {id!: int}
s: a: id: 1
u: ((#R | #Q)) & {id: 1}
p: {X=foo: 1, bar: X}
h: {_hidden: 1, "a-b": 2}
up: strings.ToUpper("x")
e: {}
long: "` + strings.Repeat("y", 120) + `"
`})
	got := indexText(t, dir)
	containsAll(t, got,
		`"#R": {files: ["a.cue"], fields: {"id": "int", "opt?": "string"}, usedAt: {"r": 1, "u": 1}}`,
		`"r.id": {kind: "int", type: "int", required: true}`,
		`"r.opt": {kind: "string", type: "string", optional: true}`,
		`"s.[string].id": {kind: "int", value: 1, required: true}`,
		// a parenthesized disjunction of definitions
		`"u": {kind: "struct", is: ["#R"], oneOf: ["#R", "#Q"], files: ["a.cue"]}`,
		// an aliased label is indexed under its name
		`"p.foo": {kind: "int", value: 1}`,
		`"p.bar": {kind: "int", value: 1}`,
		`"h._hidden": {kind: "int", value: 1}`,
		`"h.\"a-b\"": {kind: "int", value: 2}`,
		`"up": {kind: "string", value: "X"}`,
		`"e": {kind: "struct", files: ["a.cue"]}`,
		`"long": {kind: "string"}`,
		`"strings": ["a.cue"]`,
	)
	// The same declarations when the KB does not evaluate: syntax only.
	dir = writeKB(t, map[string]string{"a.cue": `package kb
#R: {id!: int}
s: [N=string]: {id!: int, name: N}
u: (#R | #Q) & {id: 1}
p: {X=foo: 1, (p.foo + "x"): 2}
e: {}
conflict: 1
conflict: 2
`})
	got = indexText(t, dir)
	containsAll(t, got,
		`errors: [`,
		`"s.[string]": {count: 0, pattern: {match: "string", alias: "N"}, files: ["a.cue"]}`,
		`"s.[string].id": {count: 0, required: true}`,
		`"s.[string].name": {count: 0, label: {alias: "N", pattern: "s.[string]"}}`,
		`"u": {oneOf: ["#R", "#Q"], files: ["a.cue"]}`,
		`"p.foo": {}`,
		`"p.(p.foo + \"x\")": {count: 0}`,
	)
}

// select reads quoted labels. A pattern with an alias is a leaf, not a
// filter: its value may use the alias, so the struct as a whole must match.
func TestSelectQueryLabels(t *testing.T) {
	dir := writeKB(t, map[string]string{"a.cue": "package kb\n\"a-b\": {x: 1, y: \"s\"}\n"})
	cases := []struct {
		term string
		code int
		out  string
	}{
		{`"a-b": x: _`, 0, "\"a-b\": x: 1\n"},
		{`"a-b": [string]: int`, 0, "\"a-b\": x: 1\n"},
		{`"a-b": [N=string]: _`, 0, "\"a-b\": {\n\tx: 1\n\ty: \"s\"\n}\n"},
		{`"a-b": [N=string]: int`, 1, ""},
	}
	for _, c := range cases {
		out, code, msg := selectQuery(dir, kbOpts{}, "", c.term)
		if code != c.code || out != c.out {
			t.Errorf("%s: exit %d, out %q, msg %q", c.term, code, out, msg)
		}
	}
}

// A value that needs an import prints as itself, in query and select, and
// a struct that needs one keeps its fields.
func TestQueryImportedValue(t *testing.T) {
	dir := writeKB(t, map[string]string{"a.cue": `package kb
import "strings"
x: strings.MinRunes(3)
y: {a: strings.MinRunes(1), b: 2}
`})
	for _, run := range []func(string, kbOpts, string, string) (string, int, string){query, selectQuery} {
		out, code, msg := run(dir, kbOpts{}, "", "x: _")
		if code != 0 || out != "x: strings.MinRunes(3)\n" {
			t.Errorf("x: exit %d, out %q, msg %q", code, out, msg)
		}
		out, _, _ = run(dir, kbOpts{}, "", "y: _")
		containsAll(t, out, "a: strings.MinRunes(1)", "b: 2")
	}
}

// The index names nested definitions, and cuts long values short.
func TestIndexNestedDefAndLongLabel(t *testing.T) {
	dir := writeKB(t, map[string]string{"a.cue": `package kb
#A: #B: {b: 1}
y: #A.#B
s: [N=string]: {name: "\(N)-` + strings.Repeat("a", 100) + `"}
s: k: {}
`})
	containsAll(t, indexText(t, dir),
		`"y": {kind: "struct", is: ["#A.#B"], files: ["a.cue"]}`,
		`expr: "\"\\(N)-`+strings.Repeat("a", 73)+`…"}}`,
	)
}

// A KB inside a module gets the files of its package from the folders
// above it, but not hidden files, generated indexes or other packages.
func TestModuleAncestorFiles(t *testing.T) {
	dir := writeKB(t, map[string]string{
		"cue.mod/module.cue": "module: \"example.com/m@v0\"\nlanguage: version: \"v0.15.0\"\n",
		"base.cue":           "package kb\nbase: 1\n",
		"_skip.cue":          "package kb\nbase: 2\n",
		".hidden.cue":        "package kb\nbase: 3\n",
		"kbindex.cue":        generatedHeader + "\npackage kb\nbase: 4\n",
		"other.cue":          "package other\nbase: 5\n",
		"sub/sub.cue":        "package kb\nsub: base + 1\n",
	})
	out, code, msg := query(filepath.Join(dir, "sub"), kbOpts{}, "", "{base: _, sub: _}")
	if code != 0 || out != "base: 1\nsub:  2\n" {
		t.Errorf("exit %d, out %q, msg %q", code, out, msg)
	}
}
