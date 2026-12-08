---
name: cueticule
description: Use the cueticule CLI with a CUE knowledge base (a folder of .cue files). Use it before you read, grep or change the .cue files of a knowledge base. It shows how the knowledge base is organized and typed. It finds where a path is declared, gives the final value of a path, and checks if a value agrees with the knowledge base.
---

# cueticule: use a CUE knowledge base

## Terms

| Term | Meaning |
| --- | --- |
| knowledge base (KB) | A folder of `.cue` files that are one CUE package. |
| path | The location of a value in the KB, for example `services.pay.db.replicas`. |
| index | The file that the `cueticule index` command writes. It describes all the paths and definitions of the KB. |
| term | A CUE expression that you give to the `cueticule query` command. |
| instance | A folder of the KB with its `.cue` files and the `.cue` files of its parent folders. CUE evaluates each instance alone. The root folder is the instance `.`. |

## Why to use this tool

In a KB, many files can set the same path. A value can also come from a
definition, a pattern or a comprehension. CUE unifies all these values.
Thus, one file does not show the final value of a path. A grep in the
`.cue` files does not show where each value comes from.

The index shows the structure and the types of the KB. The query gives
the final values and checks values against the KB.

## Procedure 1: Make and read the index

1. Make the index:

   ```sh
   cueticule index -o /tmp/kbindex.cue ./kb
   ```

   Without a folder, the tool uses the current folder. Without `-o`, it
   writes the index to stdout.

2. If the tool cannot choose the package, add `-pkg <name>`.
3. If the KB uses build tags, give each tag with `-t`, as with the `cue`
   command: `-t prod` or `-t env=prod`. Give the same tags to `query`.
4. Read all of the index. It is short: it shows the shape of the KB, not
   each value.
5. If the index is too long, make it again with `-depth 3`. The index then
   shows only the paths with three labels or fewer.

NOTE: Each entry of the index is on one line.

## Contents of the index

The `defs` block gives the definitions. The definitions are the types of
the KB. Each definition has these fields:

| Field | Contents |
| --- | --- |
| `files` | The files that declare the definition. |
| `embeds` | The definitions that this definition is made from (its parents). |
| `embeddedBy` | The definitions that are made from this definition (its children). |
| `oneOf` | If the definition is a disjunction, for example `#App \| #Job`, the definitions in it. |
| `fields` | The fields of the definition, with the values that each field accepts. |
| `usedAt` | The entries of `paths` that have this type or a child type, with the number of paths. |

The `paths` block gives the shape of the KB data, with the parent before
the children. One entry can stand for many paths. A `[string]` label in an
entry stands for all the fields at that level that have the same shape.
A `[=~"..."]` label stands for the fields that match the pattern. A label
in `( )` stands for the fields that a comprehension makes. An `[int]` label
stands for all the elements of a list.

Each entry has some of these fields:

| Field | Contents |
| --- | --- |
| `kind` | The kind of the final value: `struct`, `list`, `string`, `int`, `bool` and others. |
| `count` | The number of paths that the entry stands for. |
| `keys` | Some names of these paths. |
| `value` | The final value, if it is concrete, short and the same for all the paths. |
| `examples` | Some of the values, if they are not all the same. |
| `type` | The constraint, if it gives more data than `value`. Example: a default. |
| `is` | The definitions that the paths are declared as, with the number of paths for each. For a disjunction, the definitions that the value agrees with. |
| `oneOf` | The definitions of a disjunction, for example `#App \| #Job`. The path can be one of these types. |
| `optional`, `required` | The constraint on the field. |
| `pattern` | The pattern of the KB that the entry stands for: `match` is the constraint on the labels, `alias` is the name of the label. |
| `label` | The value comes from the label of a pattern: `alias` is the name of the label, `pattern` is the entry of the pattern, `expr` is the expression. |
| `inferred` | The paths are merged because they look the same. The KB has no pattern for them. |
| `files` | The files that declare the paths. Only a struct has this field. |
| `in` | The instances that have the paths. The index shows `in` only if it is different from the entry above. If no entry above has `in`, all the instances have the paths. |

NOTE: If the `count` of a field is less than the `count` of its parent,
some of the parent paths do not have this field.

The `errors` block shows only if the KB does not evaluate. In this
condition, the paths have no `kind`, `value` or `type`.

The `instances` block shows only if the KB has more than one instance. It
gives the files of each instance folder. Each instance also has the files
of the instances above it. If `layout: "merged"` shows, the index was made
with `-merge`, and all the files are one instance.

The `excluded` block shows the files that a build attribute such as
`@if(prod)` removes for the tags. The index does not describe these files.

CAUTION: If the index has an `errors` block, correct the errors first. Do
not trust the paths until the KB evaluates.

NOTE: The values in the index come from the evaluation of the KB. Trust
them more than the text of one `.cue` file.

## Procedure 2: Find a declaration with grep

1. Find the entry of the path in the index. Example:

   ```sh
   grep '"services\.\[string\]\.\[string\]\.replicas"' /tmp/kbindex.cue
   ```

2. Read the `files` field of the entry. If the path is not a struct, read
   the `files` field of the nearest struct above it.
3. Grep these files for the last label of the path, with line numbers:

   ```sh
   grep -n 'replicas:' svc/pay.cue svc/prod.cue
   ```

4. To find one path in a merged entry, also grep for a name from `keys`.

CAUTION: Do not grep the `.cue` files for a full path. A file can write
`a: b: c: 1`, and another file can write the same path in a `{ }` block.
Grep for the last label.

## Procedure 3: Query the KB

1. Write a term. The term is a CUE expression.
2. Run the query:

   ```sh
   cueticule query ./kb '<term>'
   ```

   If the current folder is the KB, you can omit the folder:
   `cueticule query '<term>'`.

3. If the term is long, write it in a file and use `-f <file>`. To read the
   term from stdin, use `-f -`.
4. Examine the exit code:
   - 0: The term agrees with the KB. The result is on stdout.
   - 1: The term does not agree with the KB. The error and each `file:line`
     that causes it are on stderr.
   - 2: The term is not correct CUE.

NOTE: Exit code 1 is an answer. It tells you that the value is not
permitted. It is not a failure of the tool.

The result shows only the paths that are in the term. It shows the final
values: the defaults are selected, the definitions are expanded and the
comprehensions are evaluated.

These are the usual terms:

| To get | Use this term |
| --- | --- |
| One value | `services: pay: db: replicas: _` |
| All the values below a path | `services: pay: db: _` |
| One field in all the items at one level | `services: pay: [string]: replicas: _` |
| The items with a name that matches a pattern | `monitors: [=~"-db$"]: target: _` |
| A definition with all its fields | `#Database: _` |
| A check of a value | `services: pay: db: replicas: 1` |
| A check of a type | `services: pay: web: #WebApp` |

### Query an instance

If the index has an `instances` block, the query uses the instances that
have the paths of the term. If the answers are different, each answer
starts with a `// instance:` line.

1. To query one instance, add `-in <instance>`. Get the name of the
   instance from the `in` field of the index entry.
2. To query all the instances, add `-in all`.

NOTE: A check fails (exit code 1) if one instance does not agree with the
term. The error starts with the name of the instance.

CAUTION: If the KB uses the definitions of a sibling folder, the instances
do not evaluate. The index then has an `errors` block. Make the index again
with `-merge`, and give `-merge` to each query.

## Procedure 4: Select the items that match

A usual query applies a pattern to all the items. If one item does not
agree, the query fails. To get only the items that agree, use `-select`.

1. Write a term with a pattern, for example
   `services: [string]: [string]: replicas: >2`.
2. Run the query with `-select`:

   ```sh
   cueticule query -select ./kb '<term>'
   ```

3. Examine the exit code:
   - 0: The result shows the items that agree with the term.
   - 1: No item agrees with the term.
   - 2: The term is not correct CUE, or it refers to an unknown name.

These are the usual terms:

| To get | Use this term |
| --- | --- |
| The items with a value | `services: [string]: [string]: port: 5432` |
| The items in a range | `services: [string]: [string]: replicas: >2` |
| The items of a type | `services: [string]: [string]: #Stateful` |
| The index entries of a kind (on the index file) | `paths: [string]: kind: "int"` |

NOTE: With `-select`, a type check is structural. An item agrees with
`#Stateful` if it has all the fields of `#Stateful` and their values agree.
The item can have more fields. Without `-select`, the extra fields cause an
error.

## Procedure 5: Check a change before you make it

1. Write the change as a term.
2. Query the KB with the term.
3. If the exit code is 1, read the error. It shows the declarations that do
   not agree.
4. If the exit code is 0, make the change in the `.cue` file.
5. Make the index again.

## Procedure 6: Query the index

The index is also a CUE file. Query it to find paths and types.

1. Give the index file to the query. Do not give a folder.
2. Use a pattern to select paths. Examples:

   ```sh
   cueticule query /tmp/kbindex.cue 'defs: "#Workload": usedAt: _'
   cueticule query /tmp/kbindex.cue 'paths: [=~"\\.replicas$"]: kind: _'
   cueticule query /tmp/kbindex.cue 'paths: [=~"^services\\."]: is: _'
   ```

NOTE: With a pattern, the result shows only the paths that have the field
that you ask for.

## Defaults

All the options are optional. Use them only when the defaults are wrong.

| Option | Default |
| --- | --- |
| folder or file | The current folder. |
| `-pkg` | The package with files at the top of the folder, or the only package. |
| `-t` | No build tags. |
| `-merge` | Off. Each folder is one instance. |
| `-depth` (index) | `0`: all the paths. |
| `-o` (index) | stdout. |
| `-cuepkg` (index) | `kbindex`. |
| `-select` (query) | Off. The term is unified with the KB. |
| `-in` (query) | The instances that have the paths of the term. If no instance has them, all the instances. |
| `-f` (query) | None. The term is the last argument. |

CAUTION: `cueticule query ./kb` without a term is an error (exit code 2).
To query the current folder, give only the term.

## Limits

- Without `-select`, definitions are closed. The term `x: #Stateless` fails
  if `x` is a `#Stateless` with more fields. Use `-select`, or the `usedAt`
  field of the index.
- The index does not show each value. To get the value of one path, query
  the KB.
- The comment `// not in KB` in a result shows a path that is in the term
  but not in the KB. Find the correct path in the index. The comment
  `// not in KB; a pattern of the KB allows it` shows a new name that the
  KB permits.
- The tool does not read an index file that is in the KB folder. After you
  change the KB, make the index again.
