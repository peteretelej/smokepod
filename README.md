# Smokepod

**Smokepod runs regression tests against command-line interfaces (CLIs) and Model Context Protocol (MCP) servers.**

[![CI](https://github.com/peteretelej/smokepod/actions/workflows/ci.yml/badge.svg)](https://github.com/peteretelej/smokepod/actions/workflows/ci.yml) [![npm](https://img.shields.io/npm/v/smokepod)](https://www.npmjs.com/package/smokepod) [![Go Reference](https://pkg.go.dev/badge/github.com/peteretelej/smokepod.svg)](https://pkg.go.dev/github.com/peteretelej/smokepod)

CLI tests compare stdout, stderr, and exit codes. MCP tests verify tool
responses across calls and server restarts. Both can check file contents
and deletions.

## Quick Start

Use Node.js 20+ and the path to your executable. This example tests
[Tree](https://github.com/peteretelej/tree) at `./tree` (`./tree.exe` on Windows).

```sh
npm install --save-dev smokepod

# Run ./tree --version and generate smoke/suite.json
npx smokepod draft --target ./tree --case version --out smoke -- --version
```

Review the expected results in `smoke/suite.json` before committing it.
You can also [write the tests directly](https://github.com/peteretelej/smokepod/blob/main/docs/reference/check.md#json-suites).

```sh
# Run the suite after each build
npx smokepod check --suite smoke --target ./tree
# pass version
```

Use `--case` to select a single test and `--json` for a machine-readable
[report](https://github.com/peteretelej/smokepod/blob/main/docs/reference/check.md#results).

## Examples

| Project | Coverage | Smokepod 1.4.0 results | Configuration |
| --- | --- | --- | --- |
| Tree (CLI) | Directory listings, filters, exit codes, and file changes | [Linux · 214/214 passed](https://github.com/peteretelej/tree/actions/runs/50563412715/job/156018878769) | [Core tests](https://github.com/peteretelej/tree/blob/bab56d0e5ace3cd7f2f8c2b1acaada112a16743f/smoke/suite.json) · [Linux tests](https://github.com/peteretelej/tree/blob/bab56d0e5ace3cd7f2f8c2b1acaada112a16743f/smoke/linux/suite.json) · [Workflow](https://github.com/peteretelej/tree/blob/bab56d0e5ace3cd7f2f8c2b1acaada112a16743f/.github/workflows/smokepod.yml) |
| Largefile (MCP) | Search, edits, and backup restoration after a server restart | [Linux · 21/21 passed](https://github.com/peteretelej/largefile/actions/runs/50563220729/job/156018304963) · [Windows · 21/21 passed](https://github.com/peteretelej/largefile/actions/runs/50563220729/job/156018305013) | [Tests](https://github.com/peteretelej/largefile/blob/263ff0d2e343c84230c228b7074a8648f9f4919f/smoke/v2/suite.json) · [Workflow](https://github.com/peteretelej/largefile/blob/263ff0d2e343c84230c228b7074a8648f9f4919f/.github/workflows/smokepod.yml) |

## GitHub Actions

Use the [Smokepod action](https://github.com/peteretelej/smokepod/blob/main/docs/reference/github-action.md) to run a committed suite against a build
and publish the results in the job summary.

## Coding agents

Install the [Smokepod skill](https://github.com/peteretelej/smokepod/blob/main/docs/agent-integration.md) to run checks before and after code
changes and report mismatches for review.

```sh
npx skills add peteretelej/smokepod
```

[Documentation](https://github.com/peteretelej/smokepod/blob/main/docs/README.md) · [Examples](https://github.com/peteretelej/smokepod/blob/main/examples/README.md) · [Snapshot tests](https://github.com/peteretelej/smokepod/blob/main/docs/migration.md) · [Go library](https://github.com/peteretelej/smokepod/blob/main/docs/library.md) · [Contributing](https://github.com/peteretelej/smokepod/blob/main/CONTRIBUTING.md) · [Apache 2.0](https://github.com/peteretelej/smokepod/blob/main/LICENSE)
