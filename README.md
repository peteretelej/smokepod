# Smokepod

Smokepod checks a command-line program or a Model Context Protocol (MCP) server against expected output, exit codes and file changes.

[![CI](https://github.com/peteretelej/smokepod/actions/workflows/ci.yml/badge.svg)](https://github.com/peteretelej/smokepod/actions/workflows/ci.yml)
[![npm](https://img.shields.io/npm/v/smokepod)](https://www.npmjs.com/package/smokepod)
[![Go Reference](https://pkg.go.dev/badge/github.com/peteretelej/smokepod.svg)](https://pkg.go.dev/github.com/peteretelej/smokepod)

## Check a program

An importer should report a missing input without truncating an existing
file. Start with [this suite](examples/check/suite.json), even if the
program already has the bug.

```json
{
  "version": 1,
  "cases": [{
    "id": "import.missing",
    "args": ["--fromfile", "missing", "-o", "report"],
    "input": {"report": "saved\n"},
    "expect": {"exit": 1, "stderr": "missing input\n"}
  }]
}
```

From the root of this source revision with Go 1.27, build the CLI and a
working importer. These filenames work on Windows, Linux and macOS.

```sh
go build -o smokepod.exe ./cmd/smokepod
go build -o importer.exe ./pkg/smokepod/testdata/check
./smokepod.exe check --suite examples/check --target ./importer.exe
```

Expect `pass import.missing`. The importer exits 1 as required. Arguments
are literal, stdout defaults to empty and every input must survive byte
for byte unless you specify a rewrite or deletion. The [broken importer](examples/check/)
prints the same diagnostic but fails on `files/report`.

For your own program, save a [suite](docs/reference/check.md) as
`smoke/suite.json` and use a build that supports `check`. Use the exact
executable path, including `.exe` on Windows.

```sh
smokepod check --suite smoke --target ./myapp
smokepod check --suite smoke --target ./myapp --case import.missing --json
```

Exit 0 means every selected case passed. Exit 1 means a mismatch, 2 a
configuration error and 3 a run error. Check the exit code and the
[versioned report](docs/reference/check.md#results) together.

## Next steps

- [JSON schema](schemas/suite.schema.json) and [draft recording](docs/reference/check.md#record-an-editable-draft). Review recorded output against the intended behavior before adopting it.
- [MCP example](examples/mcp/) for ordered calls, restart and restore.
- [GitHub Action](docs/reference/github-action.md) for pinned verification and platform reports. Keep trusted tests and evidence isolated from untrusted builds.
- [Coding agents](docs/agent-integration.md), [promptfoo and Inspect](examples/evals/) and [Go library](docs/library.md).

## Existing projects

The v1.2.0 CLI supports the [snapshot workflow](docs/init.md).
Keep using `verify` for shell transcripts and `run` for Docker or Playwright
configurations. [Migration and rollback](docs/migration.md) covers prior
pins and how to add checks alongside existing tests. A recorded snapshot
can preserve a bug.

[Documentation](docs/README.md) · [Examples](examples/README.md) · [Contributing](CONTRIBUTING.md) · [Apache 2.0](LICENSE)
