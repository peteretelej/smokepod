# JSON suites

A suite states what a command must do. Write `suite.json` in a directory of
your choice. The [draft 2020-12 schema](../../schemas/suite.schema.json)
supports editor validation. The Go resolver checks the document and its
selected files without running a program.

```json
{
  "version": 1,
  "cases": [
    {
      "id": "import.missing",
      "args": ["--import", "missing", "--output", "report"],
      "input": { "report": "saved\n" },
      "expect": { "exit": 1, "stderr": "missing input\n" }
    },
    {
      "id": "convert",
      "args": ["--in-place", "data"],
      "input": { "data": { "file": "samples/original.bin" } },
      "expect": {
        "files": {
          "data": { "file": "samples/converted.bin" },
          "data.tmp": { "absent": true }
        }
      }
    }
  ]
}
```

The first case requires all six bytes of `report` to survive the failure.
The second requires a specific rewrite and no temporary file. Put the two
binary files under `samples/` beside `suite.json`.

## Case fields

| Field | Meaning |
| --- | --- |
| `id` | Required. Unique across all cases, including disabled cases and variants. |
| `args` | Required array of literal strings, possibly empty. Spaces, empty arguments and patterns are preserved. NUL is invalid. |
| `variant` | Optional label. Omission gives an empty variant in the inventory. |
| `disabled` | Boolean, defaults to `false`. |
| `platforms` | Nonempty list of distinct names. Omission enables `linux`, `windows` and `darwin`. |
| `stdin` | Exact input bytes, empty by default. |
| `input` | Map of workspace paths to initial bytes, empty by default. |
| `expect.exit` | Integer from 0 through 255. Default 0. |
| `expect.stdout`, `expect.stderr` | Separate exact byte values. Both default to empty. |
| `expect.files` | Map of workspace paths to exact final bytes or `{"absent":true}`. |

Use 1 to 128 ASCII letters, digits, dots, underscores or hyphens for each
ID and explicit variant. IDs differing only in case conflict.

A byte value is a JSON string decoded as UTF-8, or `{"file":"relative/path"}`
for a regular file relative to the suite document. No whitespace, newline or
encoding conversion occurs. The empty string requires zero bytes.
`{"absent":true}` requires a missing file and only applies in `expect.files`.

Every input implicitly requires unchanged final bytes, even on nonzero exit.
An exact path in `expect.files` overrides that requirement. Other outputs
need an explicit entry to be checked. Omitting `expect` uses every default.

## Planning from Go

```go
inventory, err := smokepod.ResolveSuite("smoke", runtime.GOOS, "import.missing")
if err != nil {
    return err
}
for _, c := range inventory.Cases {
    fmt.Println(c.Platform, c.ID, c.Variant, c.Files)
}
```

Import `github.com/peteretelej/smokepod/pkg/smokepod`. Pass an explicit
local file or a directory containing `suite.json`. No directory search runs.
Leading parent steps such as `../suite.json` are allowed. On Unix, relative
paths start at the physical working directory. This works even when the
shell's `PWD` contains a symbolic link or the full working directory path
exceeds the system's path length limit. A `..` after a named component, as in
`link/../suite.json`, fails because cleaning the path could hide a link or
a missing directory.
Use an empty third argument to select every enabled case on the named
platform, in document order. A nonempty selector matches one exact ID.
An unknown, disabled or ineligible case, invalid platform or empty selection
returns an error.

`Cases` lists the selected identities and every file requirement.
`Implicit` means preserve the input bytes, `Absent` means require deletion
or nonexistence, and both false means require explicit bytes. Planning
returns a fresh inventory without exposing the private file contents.

## Runtime validation and limits

- Use UTF-8 JSON with exactly one root object. Unknown, mis-cased and
  duplicate members, nulls, malformed escapes and unpaired surrogates fail.
  Write integer tokens without fractions or exponents. The document limit
  is 1 MiB, 1,024 cases, 65,536 JSON tokens and 16 levels of nesting.
- Validation covers every case, even disabled or unselected ones. Only
  selected cases require referenced files to exist. Each reference can
  read up to 8 MiB. All selected byte values together may total 32 MiB.
  Repeated references count each time. Implicit preservation costs no
  additional bytes.
- Use relative, forward-slash paths in the document. Each path can contain
  up to 32 components of at most 255 characters each, with a total limit
  of 1,024 characters. Use printable ASCII. Avoid `< > : " \ | ? * ~`,
  empty components, `.`, `..`, trailing spaces or dots, and Windows device
  names such as `NUL` or `CON.txt`. These rules apply on every platform.
- Within each workspace and across suite references, keep one spelling
  per file and directory, including case. A file cannot be a directory
  prefix. The loader rejects symbolic links and Windows reparse points
  in the selected path and its parents, and rejects nonregular files and
  files with multiple hard links. Keep the suite stable while resolving.
- The schema checks structural constraints. Runtime checks also cover
  encoding and token syntax, IDs and selection, portable names, path
  collisions, actual files and byte budgets.

## Identity

Digests are lowercase hexadecimal SHA-256. `SuiteDigest` covers the exact
document bytes. `References` maps selected reference paths to the digest
of each file's bytes. `PlanDigest` covers the normalized selection, including
the selector, ordered cases, platform, variant, arguments, exact bytes,
file requirements and selected references. Filtering a single-case suite
changes this identity. Explicit defaults and object key order do not.

The plan uses the `smokepod.plan.v1` domain, length-prefixed fields,
counted lists and sorted map keys. It excludes absolute locations, time
and executable identity. Moving an unchanged suite keeps all three
identities. Changing line endings or removing a final newline changes
byte identity.

## Existing suites

The loader never converts or updates `.test` files, YAML configurations,
fixtures or manifests. Keep the previous CLI and Action pinned to the
versions used to record those files, or port the cases by hand in a
separate directory. See the [transcript reference](test-format.md) for
the existing format.
