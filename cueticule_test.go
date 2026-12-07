package main

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/errors"
)

const kbDir = "testdata/kb"

// buildIndex runs the index subcommand's pipeline on the test KB.
func buildIndex(t *testing.T) string {
	t.Helper()
	pkg, pfiles, err := load(kbDir, "")
	if err != nil {
		t.Fatal(err)
	}
	ix := &indexer{}
	var files []string
	for _, p := range pfiles {
		ix.rel = p.rel
		ix.file(p.f)
		files = append(files, p.rel)
	}
	var buf bytes.Buffer
	if err := writeCUE(&buf, "kbindex", pkg, files, ix.rows); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

// The index must be concrete data that satisfies its own embedded schema.
func TestIndexSatisfiesItsSchema(t *testing.T) {
	v := cuecontext.New().CompileString(buildIndex(t))
	if err := v.Validate(cue.Concrete(true)); err != nil {
		t.Fatal(errors.Details(err, nil))
	}
}

// Indexing the index must work too: it is itself a CUE package.
func TestIndexOfIndex(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(dir+"/kbindex.cue", []byte(buildIndex(t)), 0o644); err != nil {
		t.Fatal(err)
	}
	out, code, msg := query(dir, "", `index: root: fields: "#ReplicatedDB": embeds: _`)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, msg)
	}
	if want := `["#Database", "#Stateless"]`; !strings.Contains(out, want) {
		t.Errorf("got %s, want it to contain %s", out, want)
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
			for _, w := range tt.want {
				if !strings.Contains(got, w) {
					t.Errorf("output does not contain %q:\n%s", w, got)
				}
			}
		})
	}
}
