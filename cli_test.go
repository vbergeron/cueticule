package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// capture runs f with stdin set to in, and returns what it writes to stdout
// and stderr, with its exit code.
func capture(t *testing.T, in string, f func() int) (stdout, stderr string, code int) {
	t.Helper()
	dir := t.TempDir()
	open := func(name string) *os.File {
		fh, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return fh
	}
	inF := open("in")
	if _, err := inF.WriteString(in); err != nil {
		t.Fatal(err)
	}
	if _, err := inF.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	outF, errF := open("out"), open("err")
	defer inF.Close()
	defer outF.Close()
	defer errF.Close()
	oldIn, oldOut, oldErr := os.Stdin, os.Stdout, os.Stderr
	os.Stdin, os.Stdout, os.Stderr = inF, outF, errF
	defer func() { os.Stdin, os.Stdout, os.Stderr = oldIn, oldOut, oldErr }()

	code = f()

	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	return read("out"), read("err"), code
}

// cli runs the command line with args.
func cli(t *testing.T, stdin string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	return capture(t, stdin, func() int { return run(args) })
}

func TestCLIDispatch(t *testing.T) {
	cases := []struct {
		name   string
		args   []string
		code   int
		stdout string // a substring of stdout
		stderr string // a substring of stderr
	}{
		{"no command", nil, 2, "", "usage:"},
		{"help", []string{"help"}, 0, "usage:", ""},
		{"-h", []string{"-h"}, 0, "usage:", ""},
		{"unknown command", []string{"frobnicate"}, 2, "", `unknown command "frobnicate"`},
		{"guide", []string{"guide"}, 0, "name: cueticule", ""},
		{"guide with an argument", []string{"guide", "x"}, 2, "", "usage: cueticule guide"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, errOut, code := cli(t, "", c.args...)
			if code != c.code {
				t.Errorf("exit code %d, want %d", code, c.code)
			}
			if !strings.Contains(out, c.stdout) {
				t.Errorf("stdout does not contain %q:\n%s", c.stdout, out)
			}
			if !strings.Contains(errOut, c.stderr) {
				t.Errorf("stderr does not contain %q:\n%s", c.stderr, errOut)
			}
		})
	}
}

// The guide is the skill shipped in skill/SKILL.md, unchanged.
func TestCLIGuideIsTheSkill(t *testing.T) {
	want, err := os.ReadFile("skill/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	out, _, _ := cli(t, "", "guide")
	if out != string(want) {
		t.Error("guide does not print skill/SKILL.md")
	}
}

// index -o writes the same index as stdout, and leaves no temporary file.
func TestCLIIndexOutputFile(t *testing.T) {
	stdout, _, code := cli(t, "", "index", kbDir)
	if code != 0 {
		t.Fatalf("index exit code %d", code)
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "kbindex.cue")
	out, _, code := cli(t, "", "index", "-o", file, kbDir)
	if code != 0 || out != "" {
		t.Fatalf("index -o: exit code %d, stdout %q", code, out)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != stdout {
		t.Error("index -o writes another index than stdout")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("index -o leaves %d files, want 1", len(entries))
	}
	// -cuepkg names the package of the index.
	out, _, _ = cli(t, "", "index", "-cuepkg", "other", kbDir)
	containsAll(t, out, "\npackage other\n")
}

func TestCLIIndexErrors(t *testing.T) {
	// A folder that does not exist cannot hold the output.
	_, errOut, code := cli(t, "", "index", "-o", filepath.Join(t.TempDir(), "no", "x.cue"), kbDir)
	if code != 1 || !strings.HasPrefix(errOut, "cueticule: ") {
		t.Errorf("unwritable -o: exit code %d, stderr %q", code, errOut)
	}
	// A KB that does not exist.
	_, errOut, code = cli(t, "", "index", filepath.Join(t.TempDir(), "missing"))
	if code != 1 || !strings.Contains(errOut, "no such file") {
		t.Errorf("missing KB: exit code %d, stderr %q", code, errOut)
	}
	// A KB that does not evaluate still gets an index, with a warning.
	dir := writeKB(t, map[string]string{"a.cue": "package kb\nx: 1\nx: 2\n"})
	out, errOut, code := cli(t, "", "index", dir)
	if code != 0 || !strings.Contains(errOut, "warning: the KB does not evaluate") || !strings.Contains(out, "errors:") {
		t.Errorf("broken KB: exit code %d, stderr %q", code, errOut)
	}
	// A KB that does not parse warns about the file.
	dir = writeKB(t, map[string]string{"a.cue": "package kb\nx: 1\n", "b.cue": "package kb\n\ny: 1 +\n"})
	_, errOut, _ = cli(t, "", "index", dir)
	if !strings.Contains(errOut, "warning: expected operand, found 'EOF' (b.cue:3)") {
		t.Errorf("unparsable KB: stderr %q", errOut)
	}
}

func TestCLIQueryTermFile(t *testing.T) {
	term := filepath.Join(t.TempDir(), "term.cue")
	if err := os.WriteFile(term, []byte("services: pay: db: replicas: _\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	want := "services: pay: db: replicas: 3\n"
	cases := []struct {
		name  string
		stdin string
		args  []string
	}{
		{"file", "", []string{"query", "-f", term, kbDir}},
		{"stdin", "services: pay: db: replicas: _", []string{"query", "-f", "-", kbDir}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, errOut, code := cli(t, c.stdin, c.args...)
			if code != 0 || out != want {
				t.Errorf("exit code %d, stdout %q, stderr %q", code, out, errOut)
			}
		})
	}
	// The KB defaults to the current folder with -f too.
	abs, err := filepath.Abs(kbDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(abs)
	if out, _, code := cli(t, "", "query", "-f", term); code != 0 || out != want {
		t.Errorf("-f without KB: exit code %d, stdout %q", code, out)
	}
}

func TestCLIQueryErrors(t *testing.T) {
	cases := []struct {
		name   string
		args   []string
		code   int
		stderr string
	}{
		{"missing term file", []string{"query", "-f", filepath.Join(t.TempDir(), "none.cue"), kbDir}, 1, "no such file"},
		{"term file and term", []string{"query", "-f", "-", kbDir, "x: _"}, 2, "usage:"},
		{"too many arguments", []string{"query", kbDir, "x: _", "y: _"}, 2, "usage:"},
		{"no argument", []string{"query"}, 2, "usage:"},
		{"KB without term", []string{"query", kbDir}, 2, "missing term after"},
		{"term that does not parse", []string{"query", kbDir, "x: "}, 2, "expected operand"},
		{"unknown instance", []string{"query", "-in", "nope", kbDir, "team: _"}, 1, `no instance "nope"`},
		{"unknown package", []string{"query", "-pkg", "nope", kbDir, "team: _"}, 1, `no files for package "nope"`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, errOut, code := cli(t, "", c.args...)
			if code != c.code || !strings.Contains(errOut, c.stderr) {
				t.Errorf("exit code %d (want %d), stderr %q (want %q)", code, c.code, errOut, c.stderr)
			}
		})
	}
}

// The flags of query reach the query: -select, -t, -merge.
func TestCLIQueryFlags(t *testing.T) {
	out, _, code := cli(t, "", "query", "-select", kbDir, "services: [string]: [string]: #Stateful")
	if code != 0 || !strings.Contains(out, "db:") || strings.Contains(out, "web:") {
		t.Errorf("-select: exit code %d, stdout %q", code, out)
	}
	out, _, code = cli(t, "", "query", "-t", "env=prod", modDir, "env: _")
	if code != 0 || out != "env: \"prod\"\n" {
		t.Errorf("-t: exit code %d, stdout %q", code, out)
	}
	_, errOut, code := cli(t, "", "query", "-t", "nope", modDir, "env: _")
	if code != 1 || !strings.Contains(errOut, `tag "nope" is not used in any file`) {
		t.Errorf("unused -t: exit code %d, stderr %q", code, errOut)
	}
	out, _, code = cli(t, "", "query", "-merge", "testdata/merged", "x: _")
	if code != 0 {
		t.Errorf("-merge: exit code %d, stdout %q", code, out)
	}
}
