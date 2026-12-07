---
name: cueticule
description: Explore, look up and check facts in a CUE knowledge base (a folder of .cue files) with the cueticule CLI. Use it before reading, grepping or editing the .cue files of a KB, to learn how the KB is organized and typed, to find where a path is declared, to get the effective value of a path, or to check that a value or change is compatible with the KB.
---

# cueticule: working with a CUE knowledge base

A CUE knowledge base (KB) is a folder of `.cue` files. One path can be set
in several files, values come from definitions, patterns and comprehensions,
and CUE unifies all of it. So the text of one file rarely tells you a
path's final value, and grep alone misses where values come from.
cueticule gives you a **map** to learn the KB and a **query** to ask it.

## 1. Get the map

```sh
cueticule index -o /tmp/kbindex.cue ./kb     # add -pkg name if the folder has several packages
```

Read it before anything else. In a large KB, read the `defs` block and
`files` first, and grep `paths` for the part you need. `-depth 3` gives a
shorter map.

The map is CUE, with one entry per line:

- `files`: each file and the top paths it declares. Use it to find which file to open or edit.
- `defs`: the definitions, which are the KB's types. Each has `at` (where
  it is declared), `embeds` and `embeddedBy` (the taxonomy, both ways),
  `fields` (expanded, with what each field accepts) and `instances` (the data
  paths that are this type or a subtype).
- `paths`: every data path in CUE syntax, parents first. Each entry has:
  - `kind` and `value`: the evaluated result, so you can trust it over the source text
  - `type`: the constraint, for open values and defaults
  - `is`: the definitions the path is declared as
  - `at`: every `file:line` that declares it, with the expression written there
  - `via`: for a path with no declaration of its own, the pattern
    (`services.[string].[string].name`), comprehension
    (`monitors.(\(team)-\(k))`) or definition field (`#Database.port`) that
    produces it
  - `guard`: the comprehensions it is generated inside
  - `optional` and `required`
- `errors`: present if the KB does not evaluate. Then `paths` only has
  declarations, without kinds or values. Fix the errors first.

## 2. Grep

Every entry is one line, so grep the map:

```sh
grep '"services\.pay\.' /tmp/kbindex.cue             # everything under services.pay
grep '"#Database"' /tmp/kbindex.cue                   # a type, and everything that uses it
grep 'svc/pay.cue:' /tmp/kbindex.cue                  # everything declared in a file
```

Then go to the source with the `file:line` from `at`. When you grep the
`.cue` files themselves, use the labels and files the map gives you. A path
written `a: b: c: 1` in one file is `a: { b: { c: 1 } }` in another, so
grep for the last label and check the result against the map.

## 3. Query

```sh
cueticule query ./kb '<CUE term>'
cueticule query -f term.cue ./kb        # or -f - to read the term from stdin
```

The term is ordinary CUE, unified with the whole KB. The output only shows
the paths the term mentions, with final values (defaults chosen,
definitions expanded, comprehensions evaluated).

| Ask | Term |
| --- | --- |
| a value | `services: pay: db: replicas: _` |
| a whole subtree | `services: pay: db: _` |
| one field across siblings | `services: pay: [string]: replicas: _` |
| siblings whose name matches | `monitors: [=~"-db$"]: target: _` |
| a definition, expanded | `#Database: _` |
| is this value allowed? | `services: pay: db: replicas: 1` |
| does it fit this type? | `services: pay: web: #WebApp` |

- **Exit 0** means compatible, and the result is printed.
- **Exit 1** means a conflict. stderr has the error and every `file:line` involved.
  This is the answer to "is X allowed?", not a failure of the tool.
- **Exit 2** means the term itself is not valid CUE.

Before you edit the KB, write the change as a term and query it. If it
conflicts, the error shows which declarations disagree.

The map is CUE too, so you can query it to search the structure. Pass the
map *file*, not a folder:

```sh
cueticule query /tmp/kbindex.cue 'defs: "#Workload": instances: _'
cueticule query /tmp/kbindex.cue 'paths: [=~"\\.replicas$"]: value: _'
cueticule query /tmp/kbindex.cue 'paths: [=~"^services\\."]: is: _'
```

## Pitfalls

- Definitions are closed. `x: #Stateless` fails on a value that is a
  `#Stateless` with extra fields. Look at `instances` in the map instead.
- `// not in KB` in a query result marks a path that the term adds and the KB
  does not declare. Check the path in the map.
- `query` does not use CUE's module loader. Imports from the standard library
  work, but imports of other modules do not.
- Regenerate the map after you edit the KB. An index written inside the KB
  folder is skipped when indexing and querying that folder.
