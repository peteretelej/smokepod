# Check a native executable

```sh
smokepod check --suite smoke --target ./myapp
smokepod check --suite smoke --target ./myapp --case import.missing --json
```

`check` and `draft` run on Linux, macOS and Windows. FreeBSD source
builds include the existing transcript commands. Native checks and
drafts reject unsupported hosts before launch.

On Windows spell the executable name in full, for example `./myapp.exe`.
Give an absolute path or a relative path with a directory. Smokepod never
searches PATH or tries another extension. Omit `--case` to run every
enabled case for this platform. Empty and repeated selectors are invalid.
An empty selector produces no rerun suggestion. An ID such as `--json`
can be selected with `--case --json`. Add a separate `--json` flag to
request machine output, including for help and flag errors.

Try the [working example](../../examples/check/) to see how a correct
error message can accompany data loss. The [Go library](../library.md)
exposes the same operation.

## JSON suites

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
| `args` | Required for commands. Array of literal strings, possibly empty. Spaces, empty arguments and patterns are preserved. NUL is invalid. |
| `steps` | Required for [MCP sessions](#mcp-sessions). Replaces `args` and `stdin`. |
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

## MCP sessions

Use the same `check` command for a Model Context Protocol (MCP) server
that starts without arguments and speaks stdio. The [Largefile
example](../../examples/mcp/) edits a file twice and verifies that the
older backup survives a restart. A shorter case can exercise an edit
and check what the next request sees.

```json
{
  "version": 1,
  "cases": [{
    "id": "stale",
    "input": { "price.txt": "price=1\r\n" },
    "steps": [
      {
        "call": "edit_content",
        "arguments": {
          "absolute_file_path": { "path": "price.txt" },
          "preview": true,
          "changes": [{ "search": "price=1", "replace": "price=2" }]
        },
        "expect": { "files": { "price.txt": "price=1\r\n" } },
        "capture": {
          "hash": {
            "from": "/content/0/text",
            "match": "^committed=false preview=true content_hash=([^ ]+) ",
            "group": 1
          }
        }
      },
      { "write": { "path": "price.txt", "value": "price=1\r\nnote=keep\r\n" } },
      {
        "call": "edit_content",
        "arguments": {
          "absolute_file_path": { "path": "price.txt" },
          "expected_hash": { "ref": "hash" },
          "changes": [{ "search": "price=1", "replace": "price=2" }]
        },
        "expect": {
          "isError": true,
          "values": { "/content/0/type": "text" },
          "match": { "/content/0/text": "^committed=false\\nStale expected_hash" }
        }
      }
    ],
    "expect": { "files": { "price.txt": "price=1\r\nnote=keep\r\n" } }
  }]
}
```

The preview returns a hash of the original bytes. The intervening write
simulates another editor. The server must reject the old hash and preserve
both lines exactly, including their CRLF endings.

Use 1 to 32 steps. Start and end with a call. Each step has one operation.

- `call` names a discovered tool. Supply `arguments` and `expect` objects,
  even when empty. An empty expectation requires a valid tool result
  with `isError` false or omitted. `isError: true` expects a tool error.
  To require a JSON-RPC error instead, set `errorCode` to a signed
  64-bit integer and omit `isError`, `values`, `match` and `capture`.
  A transport failure cannot satisfy either error expectation.
- `write` replaces an existing regular input file. The `value` uses the
  same byte syntax as `input`. The replacement leaves final requirements
  intact, so declare any changed final bytes in the case's `expect.files`.
- `restart: true` closes stdin and requires a clean exit before a fresh
  handshake and tool discovery. Run at least one call per connection.
  Files, the private home and captures survive only within this case.

At the case level, only `expect.files` applies to sessions. Inside a
call, `expect.files` checks the named files immediately, even after an
error response. Use `expect.values` for literal JSON and `expect.match`
for Go regular expressions on strings. Keys are JSON Pointers relative
to the result object. `""` selects the whole result, `~0` denotes `~`
and `~1` denotes `/`. Object key order is immaterial. Types, array order
and number spelling matter. Matching uses the full response before
preview limits. Anchor a pattern with `^` and `$` for an exact match.

`capture` maps unique case-local names to a `from` pointer. The selected
value must exist and be non-null. To extract text, specify both `match`
and a one-based `group`. Exactly one match must produce a nonempty
group. Only successful results can supply captures. Names for tools and
captures use the case ID alphabet and length.

Two object forms are reserved in argument values, including inside arrays.
`{"ref":"name"}` inserts a previous capture with its original JSON type.
Captured data is never interpreted again. `{"path":"price.txt"}` expands
to an absolute path for an input or a declared final file in this workspace.
Keep each form to a single key. Literal strings are passed unchanged.
Give every argument the server needs. Smokepod cannot infer that omitting
an optional backup ID will select the wrong backup.

Smokepod supports the [2025-11-25 lifecycle](https://modelcontextprotocol.io/specification/2025-11-25/basic/lifecycle)
and [stdio transport](https://modelcontextprotocol.io/specification/2025-11-25/basic/transports).
It requires that revision and the tools capability, follows discovery
cursors and reads interleaved messages even while writing a request.
It answers pings with the original integer or string ID. Before restart
or shutdown, it waits within the case deadline for a line that started
in the same read as the last reply, so it can answer a split ping before
closing stdin. One request is outstanding at a time. A partial notification
can finish after the next request. An unfinished line at EOF is a run error.
Annotation priorities must be between 0 and 1 inclusive. A resource
link size must be integral. For example, `42.0` and `42e0` are valid sizes
and remain distinct for literal matching.
Invalid content metadata or notification
parameters, other server requests, unsupported versions, malformed messages,
missing replies and nonzero shutdown are run errors.
Server stderr is captured separately. A lost response can follow a
committed write. Smokepod never retries the call.

| MCP resource | Limit |
| --- | --- |
| Message | 1 MiB before newline |
| Incoming messages per connection | 256, each up to 65,536 tokens and 32 nesting levels |
| Discovery per connection | 32 pages and 512 tools |
| Response selectors per call | 16 total across values, match and capture |
| Pattern | 1 to 512 UTF-8 bytes, expanded cost up to 2,048 per pattern and 32,768 per suite |
| Pattern matching per call | 33,554,432 work units across assertions and captures |
| Captures per case | 32, up to 128 KiB encoded per value |
| Substitutions per call | 64, subject to the message limit |

Smokepod estimates pattern size before compiling. Each Go regular
expression syntax node costs one plus the number of runes it stores.
Counted repeats multiply their subtree cost by the larger of the upper
bound and the lower bound plus one. Excessive patterns fail suite
validation. Matching costs the expanded size times the full input byte
count plus one position. For captures, multiply again by one plus the
number of groups. Exceeding the work limit stops the run without matching
a shortened input.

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
file requirements, session steps and selected references. Filtering a single-case suite
changes this identity. Explicit defaults and object key order do not.

The plan uses the `smokepod.plan.v1` domain, length-prefixed fields,
counted lists and sorted map keys. It excludes absolute locations, time
and executable identity. Moving an unchanged suite keeps all three
identities. Changing line endings or removing a final newline changes
byte identity.

## What runs

The checker resolves the whole selection and prepares all workspaces
before starting a command. Each case starts in a separate working
directory containing just its inputs. Home and temporary directories
start empty. The target receives literal arguments, the specified stdin
followed by EOF, separate stdout and stderr, a C locale and per-case
home and temporary paths. Windows also gets SystemRoot. No command
string, PATH search, version probe or setup script runs.

Use a self-contained executable. Smokepod pins its path, file identity
and SHA-256, copies it exclusively under its original filename in a
private directory and checks the original and staged identities across
launch. Keep the original stable. Links, batch files and non-executable
Unix paths fail. Programs that need files alongside the original
executable, inherited environment settings or a shell need a different
execution environment.

Cases run one at a time. The checker drains both streams, stops remaining
members of the Unix process group or Windows job, and inspects every
required file. It compares bytes exactly, including binary data, CRLF
and trailing newlines. An empty regular file, missing file, directory
and special file are distinct. Only confirmed absence satisfies
`{"absent":true}`. Unreadable files, unsafe parents, links and unverifiable
observations are run errors. Unlisted additions are ignored.
After a direct command stops, the checker can inspect several files
through one open parent directory. It rechecks each shared directory's
identity before closing it. A replacement invalidates the run.

The run has a two-minute deadline. Each case gets up to ten seconds
within it. Process teardown, pipe drain and final file inspection each
have a two-second allowance, including after cancellation. The last file
comparison must finish within the inspection allowance. A late result
retains partial evidence and fails the run.

Workspace cleanup has two seconds per completed case. If a run stops
early, all pending workspaces share the remaining cleanup allowance.
This includes partially prepared workspaces if preflight fails. Cleanup
checks the deadline between removals. On Windows, Smokepod retries
locked regular files within the same allowance. On expiry it reports an error
and may leave temporary directories for manual removal. Local filesystem
operations must return for cleanup to finish. Use operating-system quotas
and an external deadline for untrusted workloads.

| Resource | Limit |
| --- | --- |
| Executable | 256 MiB |
| Unix arguments | Below 128 KiB including staged path and 9 bytes per argument |
| Windows command line | Below 32,767 UTF-16 code units |
| Each stream and checked file | 8 MiB |
| Observed streams and files combined | 64 MiB per run |
| JSON report | 16 MiB including space reserved for errors |
| Windows job | 32 active processes |

The combined observation limit includes MCP stdout, stderr, immediate
file checks and final file checks. An over-budget observation stops
dependent steps and leaves partial evidence for the failed step.
The report retains a complete reply received within the limit even
if the next message is truncated or exceeds the limit.

Unix uses a dedicated process group and marks extra file descriptors
close-on-exec before launch so inherited parent descriptors do not leak
to the target. Windows requires job
assignment at process creation. These controls cover ordinary local
programs. They do not isolate a hostile process with the same account,
access to the host or the ability to escape the group. Use a separate
security boundary for untrusted code. Isolate credentials, approved
sources, collector, reports and logs. Limit memory, disk, processes
and CPU externally. Use local storage with stable paths. Keep secrets
out of cases and target output, which can appear in evidence.

## Results

| Smokepod exit | Meaning |
| --- | --- |
| 0 | Every selected case passed |
| 1 | At least one completed mismatch, with no run errors |
| 2 | Invalid flags, suite, selection or target configuration |
| 3 | Execution, observation, cleanup or report failure |

An expected nonzero target exit can pass. A mismatch leaves subsequent
cases eligible. A run error (including a cleanup failure) stops
execution and takes precedence over a mismatch or an earlier
configuration error. A signal, timeout, missing result or truncated
observation cannot satisfy an expected exit.

`--json` writes a single version 1 object on stdout, including on
invocation errors. Check the process exit as well. A failed output
channel can leave incomplete data.
After child cleanup a termination signal can interrupt report delivery.
If the command already received a cancellation signal, it allows up to
two seconds to deliver the error report.

For a short CI log and a machine-readable report from the same run,
use `--json --summary` with `check` or `reports`. The summary goes to
stderr. It shows up to five distinct differences in suite order, with
case and field or step details, byte counts where available and a count
of omitted differences. Run errors take priority over mismatches.
The summary limits its size and omits output previews. The version 1
JSON on stdout still includes the previews and every individual result.
Keep the streams separate and restrict access to the saved report.

`--summary` requires `--json`. Using `--json` alone leaves the summary
off. Failure to deliver either requested output returns exit 3.

- `os`, `arch`, `suiteDigest`, `planDigest`, `references` and `cases`
  identify the native selection. `target` carries the resolved path
  and SHA-256 of the original. The `references` map and each selected
  case's `files` map must be present even when empty.
- `results` contains completed cases in order. Each has `id`, `variant`,
  `platform`, `status` (`pass` or `fail`), `launch` (staged path, PID and
  SHA-256), `exit`, `stdout`, `stderr`, `files` and `differences`.
  Differences pair `expected` with `actual` for a `field` such as
  `files/report`. Byte evidence includes `kind`, byte count, SHA-256
  and an escaped preview of the first 128 bytes. Grading uses full bytes.
- `errors` contains a stage and message, plus case identity and partial
  observations where available. Missing observations have no entry.
  Observed absence has `kind` equal to `absent`. A failed launch never
  creates a completed result.

For sessions, `cases[].steps` lists required operations. The result's
`mcp` object replaces direct launch and stream fields. Each entry in
`launches` records one server process, negotiated version, tools, stderr,
initialization and request/reply evidence. Exchanges distinguish `result`,
`toolError` and `error`, with `errorCode` for the last kind. `mcp.steps`
records one-based indices and launch numbers, writes, captures and file
checkpoints. A mismatch stops the sequence with a difference such as
`steps/2/values/content/0/text` and `unrun` gives the remaining count.
The checker still inspects final files after shutdown, including on a
lost reply when it can confirm the server has stopped.

Treat report contents as untrusted data when presenting them in CI.

## Validate a set of reports

For a worked CI example with two builds and two suites, see
[Check a pull request](../pull-request-checks.md).

Declare the runs you require before collecting evidence. Supply an
independently trusted suite and target SHA-256 digests from the build.
For example, after building a Linux importer and before running it,
save the expected selection separately.

```sh
set -eu
sum=$(sha256sum < ./importer)
printf '{"version":1,"runs":[{"os":"linux","arch":"amd64","sha256":"%s"}]}\n' \
  "${sum%% *}" > expected.json
```

Run the check on the corresponding native host. This shell script saves
the report and validates it even if the check fails under `set -e`.
Only `check` runs the importer. Both summaries go to the log.

```sh
set -eu
check_status=0
reports_status=0
smokepod check --suite smoke --target ./importer \
  --json --summary > linux.json || check_status=$?
smokepod reports --suite smoke --expected expected.json --report linux.json \
  --json --summary > reports.json || reports_status=$?
printf 'check exited %d, reports exited %d\n' "$check_status" "$reports_status" >&2
if [ "$check_status" -ne 0 ]; then
  exit "$check_status"
fi
exit "$reports_status"
```

Keep both files and both exit codes. The script returns the first
nonzero status. If you collect multiple suites, capture each collector's
status separately and fail the job after all collections finish if any
failed. See the [CLI and MCP collections](../../.github/workflows/ci.yml).

For a matrix, add one object per required run to `runs` and repeat
`--report` with each file path. A Linux-only request needs no other
report. Each run has exactly these fields.

| Field | Value |
| --- | --- |
| `os` | `linux`, `windows` or `darwin` |
| `arch` | Native Go architecture for that OS, such as `amd64` or `arm64` |
| `sha256` | 64 lowercase hex digits for the target executable |
| `case` | Optional exact ID as passed to `check --case`. Omit for all eligible cases. |

Use version 1, with no duplicate fields, empty filters, nulls or
unknown members. Each OS, architecture, target digest and resolved
selection must be unique. Two filenames for identical bytes do not
distinguish runs. The collector resolves the same suite on behalf of
each platform and checks the inventory, reference bytes, selected
variants, launch evidence, required observations and result consistency.
Keep the original file encodings and line endings. Changing an expected
file after the run invalidates that evidence.

Each case needs its own staged executable path. A restart reuses the
path within that session. The observed exit must fit the reporting
platform, even on a mismatch. For MCP, the collector checks initialization
messages, per-connection frame and stream budgets, and complete
discovery pages with the cursors and recorded tools. It rebuilds call
requests from the selected arguments, available typed captures and
workspace paths on the reporting platform. For each reply whose result
or error fits in the preview it validates the visible envelope and
repeats the response assertions and capture checks, and for truncated
replies it still enforces visible envelope fields and regex capture
string shapes. Missing or altered differences invalidate the report, as
do later steps after a failed checkpoint.

The collector compares each reconstructed request with its full digest
even when the preview is short. If a call uses a truncated capture, the
collector checks the encoded request length and the first 128 bytes,
including any visible part of that capture. It cannot verify omitted
bytes of a capture, response or discovery page.

The expected document is limited to 1 MiB and 32 requests. Supply
1 to 32 regular report files of at most 16 MiB each, 64 MiB combined.
The JSON output has `version`, `reports` in input order and collection
`errors`. A decodable partial run retains its completed results and its
own errors. If collection fails, human output shows only escaped
diagnostics. Use `--json` to inspect the retained evidence and keep
the original files too. Exit 0 means every requested
run passed, 1 means a complete set with mismatches, 2 indicates a bad
request and 3 indicates missing, duplicate, invalid or incomplete
evidence or a delivery failure.

Go callers use `smokepod.ValidateReports(smokepod.ReportOptions{Suite:
"smoke", Expected: "expected.json", Reports: []string{"linux.json"}})`.
Check the returned error before calling `set.Passed()`.

Validation cannot authenticate a forged report or prove that a
changed suite still asks the right questions. Collect the actual job
outcomes independently. See the [Action reference](github-action.md)
for the workflow and isolation boundary.

## Record an editable draft

Draft supports literal commands only. Write MCP expectations by hand.

```sh
smokepod draft --target ./myapp --case greet --out proposed -- greet world
smokepod draft --suite smoke --target ./myapp --case greet --out revised
```

The first form passes everything after `--` literally. The second
reuses the selected case and compares against its existing expectations,
including referenced bytes. Choose a fresh directory under an existing
parent outside your suite, targets and legacy stores. Smokepod inspects
each ancestor for suite and legacy markers, including `.test` and
`.fixture.json` files. An ordinary sibling directory with one of those
suffixes is allowed. If Smokepod cannot inspect an ancestor, drafting
stops before the target runs. Canceling this scan is a run error (exit 3).

Each invocation creates a single editable `suite.json` and any necessary
byte files. If the formatted document exceeds the byte or token limit,
Smokepod tries compact JSON with defaults omitted. It uses short file
names for binary data that cannot be written as JSON strings. When
more space is needed, it moves the largest encoded strings to files
first. Equal bytes can share a file. If the document is still too large,
Smokepod tries the shortest names for the most frequent references,
including short names from the source suite. Each reference costs three
extra JSON tokens, so both suite limits still apply. If neither layout
fits and the exit and both streams are unchanged, Smokepod tries the
selected case's original mix of inline values and file references. It
copies the resolved bytes into the proposal. A reference that conflicts
with the new `suite.json` prevents this fallback.
Smokepod validates the complete proposal and refuses to overwrite an
existing destination. An exit outside 0 through 255 cannot be recorded.

Draft exits 0 after publication, even if the observation differed.
Review exit and both streams, including any failure diagnostic.
Draft preserves input and file rules and reports file differences
separately. A recorded diagnostic can still describe a bug. Run
`check` on the proposal and review the file effects before copying any
changes into your suite. Checks never discover or approve drafts.

## Existing suites

The loader never converts or updates `.test` files, YAML configurations,
fixtures or manifests. Keep the previous CLI and Action pinned to the
versions used to record those files, or port the cases by hand in a
separate directory. See [migration and rollback](../migration.md) for prior
pins and the [transcript reference](test-format.md) for
the existing format.
