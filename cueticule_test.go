package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/errors"
)

const kbDir = "testdata/kb"

// indexText runs the index subcommand's pipeline on the KB at dir.
func indexText(t *testing.T, dir string) string {
	t.Helper()
	kf, err := load(dir, "")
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

// Each path is one line: these are the lines an agent greps for.
func TestIndexLines(t *testing.T) {
	containsAll(t, indexText(t, kbDir),
		// typed by evaluation, declared as a definition
		`"services.pay.db": {kind: "struct", is: ["#ReplicatedDB"], at: {"env/prod.cue:3": "{…}", "svc/pay.cue:3": "#ReplicatedDB & {…}"}}`,
		// several sites, final value
		`"services.pay.db.replicas": {kind: "int", value: 3, at: {"env/prod.cue:3": ">=3", "svc/pay.cue:4": "3"}}`,
		// fields with no declaration of their own say where they come from
		`"services.pay.db.port": {kind: "int", value: 5432, type: "*5432 | 3306", via: "#Database.port"}`,
		`"services.pay.db.name": {kind: "string", value: "db", via: "services.[string].[string].name"}`,
		`"monitors.\"pay-db\".target": {kind: "string", value: "db", via: "monitors.(\\(team)-\\(k)).target"}`,
		// defaults and optional fields
		`"team": {kind: "string", value: "platform", type: "string | *\"platform\"", optional: true`,
		// the taxonomy, both ways, with instances
		`"#Stateless": {at: ["base.cue:8-11"], embeds: ["#Workload"], embeddedBy: ["#WebApp", "#ReplicatedDB"]`,
		`instances: ["services.pay.db", "services.pay.web"]}`,
		// files and what they declare
		`"svc/pay.cue": ["services", "services.pay", "\"x-legacy\""]`,
	)
}

// Patterns that evaluation copies onto each instance are not listed again.
func TestIndexNoCopiedPatterns(t *testing.T) {
	if got := indexText(t, kbDir); strings.Contains(got, `"services.pay.[string]`) {
		t.Errorf("copied pattern listed:\n%s", got)
	}
}

// A quoted label is a regular field, even if it starts with #.
func TestIndexQuotedLabel(t *testing.T) {
	dir := writeKB(t, map[string]string{"a.cue": "package kb\n\"#A\": 1\n#A: {x: 1}\n"})
	containsAll(t, indexText(t, dir),
		`"\"#A\"": {kind: "int", value: 1`,
		`"#A": {at: ["a.cue:3"], fields: {"x": "1"}}`,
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
		`"x.y": {at: {"a.cue:2": "1", "b.cue:2": "2"}}`,
	)
	if v := cuecontext.New().CompileString(got); v.Validate(cue.Concrete(true)) != nil {
		t.Errorf("index of a broken KB is not valid: %v", v.Validate())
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
		`defs: "#ReplicatedDB": embeds: _`:               `["#Database", "#Stateless"]`,
		`defs: "#Workload": instances: _`:                `["services.pay.db", "services.pay.web"]`,
		`paths: [=~"^services\\.pay\\.db\\."]: value: _`: `"services.pay.db.volume": value: "pay-data"`,
	} {
		out, code, msg := query(file, "", term)
		if code != 0 {
			t.Fatalf("%s: exit %d: %s", term, code, msg)
		}
		containsAll(t, out, want)
	}

	// A pattern lists only the entries that have the field asked for.
	out, _, _ := query(file, "", `paths: [=~"^services\\."]: is: _`)
	containsAll(t, out, `"services.pay.db": is: ["#ReplicatedDB"]`)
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
		term: `services: pay: cache: _`,
		want: []string{"// not in KB"},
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
			out, code, msg := query(kbDir, "", tt.term)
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
		out, _, _ := query(kbDir, "", `monitors: [=~"-db$"]: target: _`)
		if strings.Contains(out, "pay-web") {
			t.Errorf("pay-web matched =~\"-db$\":\n%s", out)
		}
	})
}

// query refuses a KB with a syntax error instead of evaluating part of it.
func TestQueryParseError(t *testing.T) {
	dir := writeKB(t, map[string]string{"a.cue": "package kb\nx: 1 +\n"})
	_, code, msg := query(dir, "", `x: _`)
	if code != 1 || !strings.Contains(msg, "does not parse") {
		t.Errorf("exit %d, stderr %q", code, msg)
	}
}
