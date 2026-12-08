# cueticule

Make an AI agent aware of how a CUE knowledge base is organized and typed,
so it can run meaningful queries and greps.

A CUE knowledge base (KB) is spread across many files. One path can be set
in several of them, and values come from definitions, patterns and
comprehensions. An agent that only reads files and greps sees the text, not
the result: it misses where a value comes from and what type it has.
cueticule gives it two tools:

- `index` writes an **index** of the KB: its types and the shape of its
  data, one entry per line, with the files that declare each struct.
- `query` **asks** the KB: it unifies a CUE term with the whole KB and prints
  the answer, or the conflict with the locations involved.

The index is CUE too, so `query` works on it as well. `guide` prints the
instructions for agents, which are also a ready-made agent skill.

## Install

```sh
go install github.com/vbergeron/cueticule@latest
```

Or install a prebuilt binary from the latest
[release](https://github.com/vbergeron/cueticule/releases), on Linux x64:

```sh
curl -sSfL https://github.com/vbergeron/cueticule/releases/latest/download/cueticule_linux_amd64.tar.gz \
  | tar -xz --strip-components=1 cueticule_linux_amd64/cueticule
sudo mv cueticule /usr/local/bin/
```

or on macOS arm64:

```sh
curl -sSfL https://github.com/vbergeron/cueticule/releases/latest/download/cueticule_darwin_arm64.tar.gz \
  | tar -xz --strip-components=1 cueticule_darwin_arm64/cueticule
sudo mv cueticule /usr/local/bin/
```

Each archive has a `.sha256` checksum next to it on the release.

To give the skill to an agent, for example Claude Code in the repository that
holds your KB:

```sh
mkdir -p .claude/skills/cueticule
cueticule guide > .claude/skills/cueticule/SKILL.md
```

## index

```sh
cueticule index [-pkg name] [-t tag]... [-merge] [-cuepkg kbindex] [-depth n] [-o kbindex.cue] [dir|file]
```

| Option | Default |
| --- | --- |
| `dir\|file` | `.`, the current folder |
| `-pkg` | the package with files at the top of the folder, or the only package |
| `-t` | no tags |
| `-merge` | off: one instance per folder |
| `-cuepkg` | `kbindex` |
| `-depth` | `0`: no limit |
| `-o` | stdout |

The index describes the **shape** of the KB, not each of its values.
Siblings that share a shape become one entry, labeled `[string]`, with a
`count`, some `keys`, the types they are declared as, and the files that
declare them. These siblings are:
- the fields of a pattern (`[string]`, `[=~"^a"]`), each under the pattern
  it matches;
- the fields that a comprehension generates, labeled `(expr)`;
- sibling structs with mostly the same fields, marked `inferred`, which
  have no `pattern` object;
- the elements of a list of structs or lists, labeled `[int]`. A list of
  scalars keeps its value on one line.

A KB with 500 services in 20 files gives 5 entries under `services`. The
output starts with its own schema, so `cue vet -c kbindex.cue` checks it.
The data follows, with one entry per line. On `testdata/kb`:

```cue
pkg: "kb"
defs: {
	"#Stateless": {files: ["base.cue"], embeds: ["#Workload"], embeddedBy: ["#WebApp", "#ReplicatedDB"], fields: {"name": "string", "replicas": "int & >=2"}, usedAt: {"services.[string].[string]": 2}}
	// ...
}
paths: {
	"services.[string].[string]": {kind: "struct", count: 2, keys: ["db", "web"], is: {"#ReplicatedDB": 1, "#WebApp": 1}, pattern: {match: "string", alias: "Name"}, files: ["svc/base.cue", "svc/pay.cue", "svc/prod.cue"]}
	"services.[string].[string].replicas": {kind: "int", count: 2, examples: [3, 2]}
	"services.[string].[string].volume": {kind: "string", count: 1, value: "pay-data"}
	"monitors.(\\(team)-\\(k))": {kind: "struct", count: 2, keys: ["pay-db", "pay-web"], files: ["svc/prod.cue"]}
	"team": {kind: "string", value: "platform", type: "string | *\"platform\"", optional: true, in: ["svc"]}
	// ...
}
```

- `defs`: the types, with the taxonomy in both directions (`embeds` and
  `embeddedBy`), their expanded `fields`, and `usedAt`, which gives the
  entries of `paths` that have each type, with the number of paths.
- `paths`: the shape of the data. `kind`, `value`, `examples` and `type`
  come from evaluation. `is` comes from the declarations, including the
  ones made through a pattern. For a disjunction of definitions
  (`#App | #Job`), `oneOf` lists them and `is` gives the ones each value
  fits: `is: {"#Job": 2, "#App": 1}`. A field with a lower `count` than
  its parent is missing from some of the parent's paths.
- `files` is an inverted index, for structs only: the files that declare
  each struct entry. To find the declaration of a field, grep its last
  label in the files of its struct.

Types and values come from evaluation, and files from syntax. If the KB
does not evaluate, the index lists the `errors` and the declarations,
without types. An index written inside the KB folder is skipped by later
runs.

### Instances

Like CUE, each folder with files of the package is an **instance**: the
files of the folder, plus those of the package in its parent folders, up to
the module root (`cue.mod`), or up to the folder given without a module. A
KB with its schema at the top and its data in `dev/` and `prod/` has three
instances: `.`, `dev` and `prod`. `dev` and `prod` do not see each other.

The index merges the instances. `instances` lists them with their own
files, and `in` gives the instances of an entry when they differ from those
of the entry above it. Values that differ between instances become
`examples`. With `testdata/envs`:

```cue
instances: {
	".": {files: ["base.cue"]}
	"dev": {files: ["dev/dev.cue"]}
	"prod": {files: ["prod/prod.cue"]}
}
paths: {
	"services": {kind: "struct", files: ["base.cue", "dev/dev.cue", "prod/prod.cue"]}
	"services.[string]": {kind: "struct", count: 2, keys: ["api", "web"], is: ["#Svc"], pattern: {match: "string", alias: "N"}, files: ["base.cue", "dev/dev.cue", "prod/prod.cue"], in: ["dev", "prod"]}
	"services.[string].replicas": {kind: "int", count: 2, examples: [1, 3, 2]}
	"debug": {kind: "bool", value: true, in: ["dev"]}
}
```

A KB written as one package over several folders, where a folder uses what
a sibling declares, does not evaluate this way. `-merge` evaluates all the
files under the folder as one instance; the index then says
`layout: "merged"`.

### Modules and tags

CUE's loader builds each instance. If a `cue.mod` is at or above the folder,
imports of the module and of its dependencies resolve. When the folder holds several
packages, the one with files at the top of the folder is taken; else choose
with `-pkg`. `-t` sets build tags, as with `cue -t`: `-t prod` keeps the files
marked `@if(prod)`, and `-t env=prod` fills a field marked `@tag(env)`. The
index lists in `excluded` the files that a build attribute removes.

## query

```sh
cueticule query [-select] [-in instance] [-pkg name] [-t tag]... [-merge] [-f termfile|-] [dir|file] [term]
```

| Option | Default |
| --- | --- |
| `dir\|file` | `.`, the current folder: with one argument, it is the term (or the KB, with `-f`) |
| `-select` | off: the term is unified with the KB |
| `-in` | the instances that have the paths of the term, else all |
| `-pkg`, `-t`, `-merge` | as for `index` |
| `-f` | none: the term is the last argument |

From inside the KB, `cueticule query 'team: _'` is enough.

The term is ordinary CUE, unified with the whole KB:

- `_` asks what is there. The output shows only the paths the term mentions,
  with final values: defaults chosen, definitions expanded, comprehensions
  evaluated.
- A concrete value or a constraint checks it. If the term conflicts with the
  KB, you get the error with the locations involved, and the exit code is 1.
- A pattern matches several fields at one level: `[string]` matches all of
  them, and `[=~"-db$"]` matches those whose name matches.
- The term can use the KB's own definitions.
- Paths the KB does not declare are marked `// not in KB`, or
  `// not in KB; a pattern of the KB allows it` when a pattern of the KB
  such as `[Name=string]: {...}` matches their label.

```console
$ cueticule query testdata/kb 'services: pay: [string]: replicas: _'
services: pay: {
	db: replicas: 3
	web: replicas: 2
}

$ cueticule query testdata/kb 'services: pay: db: replicas: 1'
services.pay.db.replicas: conflicting values 1 and 3:
    query:1:30
    testdata/kb/svc/pay.cue:4:12
```

### Instances

`query` runs on the instances that have a path of the term in full, up to
its first pattern. If none has one, it runs on all of them. When the
answers agree, it prints one; else each answer has a header:

```console
$ cueticule query testdata/envs 'services: api: replicas: _'
// instance: dev
services: api: replicas: 1

// instance: prod
services: api: replicas: 3
```

`-in prod` queries one instance, and `-in all` all of them. A check fails
(exit 1) if one instance does not agree. In select mode, the exit code is
0 if one instance matches.

### Select mode

With `-select`, the term is a filter, not a constraint on the whole KB:

- A pattern keeps the fields whose value matches, and drops the others. A
  plain query would fail on the first field that conflicts.
- A definition is an open type: `x: #Stateful` matches a value with all the
  fields of `#Stateful` that satisfies them, even with more fields. A plain
  query fails on the extra fields, because definitions are closed.
- A regular field must exist and match. If nothing matches, the exit code
  is 1.

```console
$ cueticule query -select testdata/kb 'services: [string]: [string]: replicas: >2'
services: pay: db: replicas: 3

$ cueticule query -select testdata/kb 'services: [string]: [string]: #Stateful'
services: pay: db: {
	name:     "db"
	port:     5432
	replicas: 3
	volume:   "pay-data"
}
```

The match is structural: `db` also matches `#WebApp`, because it has a
`port` and two replicas.

### Query the index

Querying the index searches the structure of the KB. Pass the index file:

```console
$ cueticule query kbindex.cue 'defs: "#Stateless": usedAt: _'
defs: "#Stateless": usedAt: "services.[string].[string]": 2

$ cueticule query kbindex.cue 'paths: [=~"^services\\."]: is: _'
paths: "services.[string].[string]": is: {
	"#ReplicatedDB": 1
	"#WebApp":       1
}

$ cueticule query -select kbindex.cue 'paths: [string]: kind: "int"'
paths: {
	"services.[string].[string].port": kind: "int"
	"services.[string].[string].replicas": kind: "int"
}
```

## Limitations

- Without `-select`, definitions are closed, so a term like `x: #Stateless`
  fails on a value that is a more specific `#Stateless` with extra fields.
  Use `-select` for a structural check, or the index's `usedAt` for the
  declared types.
- In select mode, the term is read as syntax: a struct of plain fields is
  navigated, and any other expression is compared with the value. Aliases
  and comprehensions in the term are compared as a whole.
