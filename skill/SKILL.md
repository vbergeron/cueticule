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

2. If the folder has more than one package, add `-pkg <name>`.
3. If the KB is large, add `-depth 3`. The index then shows only the
   paths with three labels or fewer.
4. Read the `defs` block and the `files` block first.
5. Read the `paths` block, or grep it for the part of the KB that you need.

NOTE: Each entry of the index is on one line.

## Contents of the index

The `files` block gives each file and the paths that it declares. Use it to
find the file to read or to change.

The `defs` block gives the definitions. The definitions are the types of
the KB. Each definition has these fields:

| Field | Contents |
| --- | --- |
| `at` | The location where the definition is declared. |
| `embeds` | The definitions that this definition is made from (its parents). |
| `embeddedBy` | The definitions that are made from this definition (its children). |
| `fields` | The fields of the definition, with the values that each field accepts. |
| `instances` | The paths that have this type or a child type. |

The `paths` block gives each path of the KB data, with the parent before
the children. Each path has some of these fields:

| Field | Contents |
| --- | --- |
| `kind` | The kind of the final value: `struct`, `list`, `string`, `int`, `bool` and others. |
| `value` | The final value, if it is concrete and short. |
| `type` | The constraint, if it gives more data than `value`. Example: a default. |
| `is` | The definitions that the path is declared as. |
| `at` | Each `file:line` that declares the path, with the expression at that line. |
| `via` | The source of a path that has no declaration: a pattern, a comprehension or a definition field. |
| `guard` | The comprehensions that make the path. |
| `optional`, `required` | The constraint on the field. |

The `errors` block shows only if the KB does not evaluate. In this
condition, the paths have no `kind`, `value` or `type`.

CAUTION: If the index has an `errors` block, correct the errors first. Do
not trust the paths until the KB evaluates.

NOTE: The values in the index come from the evaluation of the KB. Trust
them more than the text of one `.cue` file.

## Procedure 2: Find data with grep

1. Grep the index. Examples:

   ```sh
   grep '"services\.pay\.' /tmp/kbindex.cue    # all the paths in services.pay
   grep '"#Database"' /tmp/kbindex.cue          # a type, and the paths that use it
   grep 'svc/pay.cue:' /tmp/kbindex.cue         # all the declarations in one file
   ```

2. Find the `file:line` in the `at` field of the result.
3. Open the `.cue` file at that line.

CAUTION: Do not grep the `.cue` files for a full path. A file can write
`a: b: c: 1`, and another file can write the same path in a `{ }` block.
Grep for the last label. Then compare the result with the index.

## Procedure 3: Query the KB

1. Write a term. The term is a CUE expression.
2. Run the query:

   ```sh
   cueticule query ./kb '<term>'
   ```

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

## Procedure 4: Check a change before you make it

1. Write the change as a term.
2. Query the KB with the term.
3. If the exit code is 1, read the error. It shows the declarations that do
   not agree.
4. If the exit code is 0, make the change in the `.cue` file.
5. Make the index again.

## Procedure 5: Query the index

The index is also a CUE file. Query it to find paths and types.

1. Give the index file to the query. Do not give a folder.
2. Use a pattern to select paths. Examples:

   ```sh
   cueticule query /tmp/kbindex.cue 'defs: "#Workload": instances: _'
   cueticule query /tmp/kbindex.cue 'paths: [=~"\\.replicas$"]: value: _'
   cueticule query /tmp/kbindex.cue 'paths: [=~"^services\\."]: is: _'
   ```

NOTE: With a pattern, the result shows only the paths that have the field
that you ask for.

## Limits

- Definitions are closed. The term `x: #Stateless` fails if `x` is a
  `#Stateless` with more fields. To find the paths of a type, use the
  `instances` field of the index.
- The comment `// not in KB` in a result shows a path that is in the term
  but not in the KB. Find the correct path in the index.
- The tool does not use the CUE module loader. Imports from the CUE
  standard library work. Imports from other modules do not work.
- The tool does not read an index file that is in the KB folder. After you
  change the KB, make the index again.
