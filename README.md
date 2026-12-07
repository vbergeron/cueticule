# cueticule

Make an AI agent aware of how a CUE knowledge base is organized and typed,
so it can run meaningful queries and greps.

A CUE knowledge base (KB) is spread across many files. One path can be set
in several of them, and values come from definitions, patterns and
comprehensions. An agent that only reads files and greps sees the text, not
the result: it misses where a value comes from and what type it has.
cueticule gives it two tools:

- `index` writes an **index** of the KB: its types and every path, one per
  line, with the evaluated value and every `file:line` that declares it.
- `query` **asks** the KB: it unifies a CUE term with the whole KB and prints
  the answer, or the conflict with the locations involved.

The index is CUE too, so `query` works on it as well. `guide` prints the
instructions for agents, which are also a ready-made agent skill.

## Install

```sh
go install github.com/vbergeron/cueticule@latest
```

To give the skill to an agent, for example Claude Code in the repository that
holds your KB:

```sh
mkdir -p .claude/skills/cueticule
cueticule guide > .claude/skills/cueticule/SKILL.md
```

## index

```sh
cueticule index [-pkg name] [-cuepkg kbindex] [-depth n] [-o kbindex.cue] <dir|file>
```

The output starts with its own schema, so `cue vet -c kbindex.cue` checks
it. The data follows, with one entry per line. On `testdata/kb`:

```cue
pkg: "kb"
files: {
	"base.cue": ["#Workload", "#Stateless", "#Stateful"]
	"svc/pay.cue": ["services", "services.pay", "\"x-legacy\""]
	// ...
}
defs: {
	"#Stateless": {at: ["base.cue:8-11"], embeds: ["#Workload"], embeddedBy: ["#WebApp", "#ReplicatedDB"], fields: {"name": "string", "replicas": "int & >=2"}, instances: ["services.pay.db", "services.pay.web"]}
	// ...
}
paths: {
	"services.[string].[string].name": {kind: "string", type: "string", at: {"svc/base.cue:6": "Name"}}
	"services.pay.db": {kind: "struct", is: ["#ReplicatedDB"], at: {"env/prod.cue:3": "{…}", "svc/pay.cue:3": "#ReplicatedDB & {…}"}}
	"services.pay.db.name": {kind: "string", value: "db", via: "services.[string].[string].name"}
	"services.pay.db.port": {kind: "int", value: 5432, type: "*5432 | 3306", via: "#Database.port"}
	"services.pay.db.replicas": {kind: "int", value: 3, at: {"env/prod.cue:3": ">=3", "svc/pay.cue:4": "3"}}
	"monitors.\"pay-db\".target": {kind: "string", value: "db", via: "monitors.(\\(team)-\\(k)).target"}
	"team": {kind: "string", value: "platform", type: "string | *\"platform\"", optional: true, at: {"svc/base.cue:9": "string | *defaultTeam"}}
	// ...
}
```

- `files`: what each file declares, so the agent knows which file to open.
- `defs`: the types, with the taxonomy in both directions (`embeds` and
  `embeddedBy`), their expanded `fields`, and their `instances`.
- `paths`: each path in CUE syntax. `kind`, `value` and `type` come from
  evaluation. `is` gives the definitions the path is declared as, and `at`
  gives every declaration site with the expression written there. A path
  with no declaration of its own has `via`, which points to the pattern,
  comprehension or definition field that produces it.

Locations come from syntax, and types and values from evaluation. If the KB
does not evaluate, the index lists the `errors` and the declarations, without
types. An index written inside the KB folder is skipped by later runs.

## query

```sh
cueticule query [-pkg name] [-f termfile|-] <dir|file> [term]
```

The term is ordinary CUE, unified with the whole KB:

- `_` asks what is there. The output shows only the paths the term mentions,
  with final values: defaults chosen, definitions expanded, comprehensions
  evaluated.
- A concrete value or a constraint checks it. If the term conflicts with the
  KB, you get the error with the locations involved, and the exit code is 1.
- A pattern matches several fields at one level: `[string]` matches all of
  them, and `[=~"-db$"]` matches those whose name matches.
- The term can use the KB's own definitions.
- Paths the KB does not declare are marked `// not in KB`.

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

Querying the index searches the structure of the KB. Pass the index file:

```console
$ cueticule query kbindex.cue 'defs: "#Stateless": instances: _'
defs: "#Stateless": instances: ["services.pay.db", "services.pay.web"]

$ cueticule query kbindex.cue 'paths: [=~"\\.replicas$"]: value: _'
paths: {
	"services.pay.db.replicas": value: 3
	"services.pay.web.replicas": value: 2
}
```

## Limitations

- Files are loaded without CUE's module loader. All `.cue` files of the
  package under the folder are evaluated together. Imports from the standard
  library work, but imports of other modules do not resolve yet.
- Definitions are closed, so a term like `x: #Stateless` fails on a value that
  is a more specific `#Stateless` with extra fields. Unification answers "is it
  exactly compatible?" and not "is it a subtype?". The index's `instances`
  answers the second question for declared types.
