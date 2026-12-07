# cueticule

A thin, queryable skin over your CUE knowledge base.

A CUE knowledge base is usually spread across many files, and one path can be
set in several of them. cueticule gives you two commands to work with it
without loading everything:

- `index` writes a self-described index of the knowledge base, in CUE.
- `query` unifies a CUE term with the whole knowledge base and prints the
  answer.

## Install

```sh
go install github.com/vbergeron/cueticule@latest
```

## index

```sh
cueticule index [-pkg name] [-cuepkg kbindex] -o kbindex.cue ./my-kb
```

The output starts with its own schema (`#Index`, `#Node`, `#Site`, `#Ref`,
`#Import`, `#Loc`), followed by an `index` field that must satisfy it, so
`cue vet kbindex.cue` checks the index. The data is a tree laid out like the
knowledge base. Each label is a node with:

- `kind`: `def`, `field`, `pattern` or `let`
- `sites`: every place it is declared, with `file:line` and a one-line summary
  of the value, so a path set in several files has several sites
- `embeds`: the definitions a definition is built from, which form the
  taxonomy
- `refs`: the definitions it uses
- `fields`: its children

The index is built from syntax only. It is fast and works even on files that
do not evaluate. Write it outside the knowledge base folder, or a later run
will index it too.

## query

```sh
cueticule query [-pkg name] [-f termfile] <dir|file> [term]
```

The term is ordinary CUE, unified with the whole knowledge base:

- `_` asks what is there. The output shows only the paths the term mentions,
  with final values: defaults chosen, definitions expanded, comprehensions
  evaluated.
- A concrete value or a constraint checks it. If the term conflicts with the
  knowledge base, you get the error with the locations involved, and the exit
  code is 1.
- `[string]` matches every field at that level.
- The term can use the knowledge base's own definitions.
- Paths the knowledge base does not declare are marked `// not in KB`.

Examples, using `testdata/kb`:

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

The index is a CUE package too, so `query` works on it as well:

```console
$ cueticule query kbindex.cue 'index: root: fields: "#ReplicatedDB": embeds: _'
index: root: fields: "#ReplicatedDB": embeds: ["#Database", "#Stateless"]
```

## Limitations

- `query` loads files without CUE's module loader. Imports from the standard
  library work, but imports of other modules do not resolve yet.
- Definitions are closed, so a term like `x: #Stateless` fails on a value that
  is a more specific `#Stateless` with extra fields. Unification answers "is it
  exactly compatible?" and not "is it a subtype?".
