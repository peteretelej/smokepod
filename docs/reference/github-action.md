# GitHub Action

## Check an executable

Build your target first. With `mode: check` the Action runs
[`smokepod check`](check.md) once and never records or updates tests.

| Input | Meaning in check mode |
| --- | --- |
| `suite` | Required. Trusted directory containing `suite.json` or a JSON file. |
| `target` | Required. Literal executable path including a directory, for example `./build/importer.exe`. |
| `cli-version` | Required. Exact release version with optional prerelease, without the tag's leading `v`. |
| `cli-sha256` | Required. All 64 lowercase hex digits for this platform's CLI, pinned by the caller. |
| `cli-path` | Optional. Copy this local file instead of downloading the release asset. The same pins apply. |
| `log-previews` | Optional. Set to `'true'` to show bounded, escaped command arguments and expected and observed values in the step log. Defaults to `'false'`. |
| `rerun-command` | Optional. Display a project command in the summary. Supply one printable line of up to 1,024 bytes. Smokepod never executes it. |

Use ordinary local paths without links or control characters. Include
`.exe` for the Windows target. Use native Windows or relative paths with
Git Bash. Use `./` before names beginning with a dash. Omit all legacy
inputs. Their defaults, including `install: true`, `version: latest` and
`target-mode: shell`, have no effect on check. Other values fail.

The Action uses Bash on GitHub runners. Without `cli-path` it uses curl
over HTTPS to fetch the exact tag `v` plus `cli-version`. The asset name
is `smokepod_<os>_<arch>`, with `.exe` appended on Windows. Linux,
macOS and Windows map to `linux`, `darwin` and `windows`. Runner X64 and
ARM64 map to `amd64` and `arm64`. The Action checks the private copy
under `RUNNER_TEMP` against your digest with `sha256sum` or macOS
`shasum`, then checks the version token and command support. It never
adds a directory to PATH. Allow 256 MiB for the CLI and 120 seconds
for download. Supply trusted runner tools and a fresh temporary directory
outside the checkouts.

### Try the local Action

This complete job runs in a checkout of this Smokepod revision. The CLI
version is a synthetic test value. The locally calculated digest exercises
copy verification. Neither establishes a release or a trusted build.

```yaml
name: Check example
on: [push]
permissions:
  contents: read
jobs:
  check:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@fbc6f3992d24b796d5a048ff273f7fcc4a7b6c09
        with:
          persist-credentials: false
      - uses: actions/setup-go@924ae3a1cded613372ab5595356fb5720e22ba16
        with:
          go-version-file: go.mod
          cache: false
      - id: build
        shell: bash
        run: |
          set -euo pipefail
          go build -o importer ./pkg/smokepod/testdata/check
          go build -o cli -ldflags='-X github.com/peteretelej/smokepod/pkg/smokepod.Version=2.0.0-ci.1' ./cmd/smokepod
          sum=$(sha256sum < cli)
          printf 'digest=%s\n' "${sum%% *}" >> "$GITHUB_OUTPUT"
      - id: checked
        uses: ./
        with:
          mode: check
          suite: examples/check
          target: ./importer
          cli-path: ./cli
          cli-version: 2.0.0-ci.1
          cli-sha256: ${{ steps.build.outputs.digest }}
      - uses: actions/upload-artifact@b7c566a772e6b6bfb58ed0dc250532a479d7789f
        if: always() && steps.checked.outputs.report-path != ''
        with:
          name: check-linux
          path: ${{ steps.checked.outputs.report-path }}
          if-no-files-found: error
```

To see a failure, add `-ldflags='-X main.behavior=truncate'` to the
importer build. The summary shows `import.missing` and the expected and
observed bytes for `files/report`. The complete version 1 JSON file stays
available through `report-path`, including on mismatch. Treat all its
contents as untrusted, including control characters in previews. Keep
fixtures free of secrets and restrict artifact access.

### Read a failed check

With the matching CLI, the failed step shows up to five distinct
differences in suite order, subject to a size limit. For example, the
broken importer exits 1 as expected but empties an input file.

```text
fail import.missing · examples/check/suite.json:5
  command: broken
  files/report (preserve input): expected file (6 bytes), observed file (0 bytes)
```

The summary includes escaped previews, a focused rerun of the first
failing case and the full suite command. For an MCP checkpoint it names
the tool, step number and number of unrun steps. When the previews and
byte counts match but the contents differ, the summary shows enough of
each SHA-256 digest to distinguish them. Repeated differences share one
comparison when their fields and full evidence match. Each case keeps
its own result in JSON. A source line identifies the case ID in the
original suite, when its bytes can be verified.

Reruns assume the same checkout, executable and fixture setup. For a
project that requires an extra setup step, supply a trusted command
such as `rerun-command: ./scripts/check-importer`. Never derive it from
target output. The command is displayed separately from the focused
rerun. Older CLI pins may only produce the original job summary.

`log-previews` controls only the step log. Even when it is off, the
job summary shows expected and observed value previews and can show
literal CLI arguments from the verified suite for failed cases. Keep
secrets out of arguments, fixtures and output. Escaping does not hide
them.

By default, the step log includes case names, locations, fields,
exit codes and byte counts. Enable `log-previews` only when arguments
and output can be public. The JSON report is unchanged. For incomplete
runs, the log reports the error stage and points to the summary. A run
error takes priority over any mismatches.

The step fails on a mismatch, invalid configuration, execution failure,
invalid report or local delivery error. `check-status` contains the
[exit code](check.md#results) only after validation and successful local
summary and log delivery. Check step and job outcomes too. The Action escapes and
bounds its summary below 1 MiB. The adjacent `summary.md` retains the
same bytes. GitHub assigns each step its own summary file. An upload
failure at GitHub can lose a summary without failing that step.

### Protect an independent check

For a released version pin the Action to its reviewed full 40-character
commit SHA in `uses`. Separately pin the matching CLI version and each
platform's SHA-256 from reviewed build evidence. Verify these values
outside the download path. A checksum from the same mutable release
cannot establish that trust. See [Check a pull request](../pull-request-checks.md)
for the v1.4.0 pin and separate correctness and comparison jobs.

A trusted workflow can also check out the reviewed wrapper
into `tools` and call `uses: ./tools` with a separately verified CLI.
This fragment assumes protected variables holding the reviewed full
commit IDs, exact version and Linux CLI digest. Prepare the CLI at
`./trusted/cli` and the project-built executable at `./candidate/app`
in separate disposable jobs. Transfer only the selected artifacts
through a trusted channel. Keep the candidate out of the tools and
suite checkouts. Use `permissions: { contents: read }`.

```yaml
- name: Require immutable checkouts
  shell: bash
  env:
    TOOLS: ${{ vars.SMOKEPOD_COMMIT }}
    SUITE: ${{ vars.SUITE_COMMIT }}
  run: |
    [[ "$TOOLS" =~ ^[0-9a-f]{40}$ && "$SUITE" =~ ^[0-9a-f]{40}$ ]]
- uses: actions/checkout@fbc6f3992d24b796d5a048ff273f7fcc4a7b6c09
  with:
    repository: peteretelej/smokepod
    ref: ${{ vars.SMOKEPOD_COMMIT }}
    path: tools
    persist-credentials: false
- uses: actions/checkout@fbc6f3992d24b796d5a048ff273f7fcc4a7b6c09
  with:
    ref: ${{ vars.SUITE_COMMIT }}
    path: expectations
    persist-credentials: false
- uses: ./tools
  with:
    mode: check
    suite: expectations/smoke
    target: ./candidate/app
    cli-path: ./trusted/cli
    cli-version: ${{ vars.SMOKEPOD_VERSION }}
    cli-sha256: ${{ vars.SMOKEPOD_LINUX_SHA256 }}
```

Validate the variables before checkout. Never let an empty ref fall
back to the branch under test. Preserve exact suite bytes across
platforms by distributing one immutable archive including all references.
Record target digests independently at build time.

These examples and this repository's [CI](../../.github/workflows/ci.yml)
are functional checks. A pull request can change its own workflow or
suite. A process with the runner's rights can also tamper with files,
the verifier and workflow commands. For hostile code, enforce all of
the following outside the pull request's authority.

- Control the workflow, suite selection, tool pins, builder and evidence
  collector. Give the build no secrets, persisted credentials, writable
  shared caches or access to the verifier. Never run pull request code
  in a privileged `pull_request_target` job.
- Confine the candidate under a separate identity with only its staged
  executable, case files, private home and temporary space. Deny access
  to the original suite, CLI, process handles, runner commands and
  reports. Enforce process, CPU, memory, disk and network limits.
  A private directory alone does not provide that isolation.
- Collect evidence in a trusted process. Use distinct artifact names,
  run the collector with `if: always()` and require every dependency's
  `result` to be `success`. Reconcile the
  [independent run list](check.md#validate-a-set-of-reports) even when
  all job counts look right. A newly edited suite can omit checks.
  Review intended expectation changes separately before changing the
  trusted selection.

See GitHub's [secure use guidance](https://docs.github.com/en/actions/reference/security/secure-use)
and [workflow command reference](https://docs.github.com/en/actions/reference/workflows-and-actions/workflow-commands).

## Legacy modes

Existing `record`, `verify` and `run` calls retain their own installer
and arguments. The examples below pin the prior v1.2.0 Action and CLI.
Use them with trusted inputs and trusted code. They do not support the
new JSON suite or the check mode pins. The old installer defaults to
`latest` and uses checksums from the same release. For a separately
verified CLI and `install: 'false'` on a controlled PATH, follow
[migration and rollback](../migration.md#roll-back-to-v120).

### Basic usage

```yaml
- uses: peteretelej/smokepod@0a03e7d03b8d6bf6f8da2c51cdb4d48305a1a0f2
  with:
    mode: verify
    version: v1.2.0
    target: /bin/bash
    tests: tests/
    fixtures: fixtures/
```

### Legacy inputs

| Input | Required | Default | Description |
|-------|----------|---------|-------------|
| `mode` | yes | - | `record`, `verify`, or `run` |
| `target` | for record/verify | - | Target command (e.g. `/bin/sh`, `cmd.exe`, `./my-tool`) |
| `target-args` | no | - | Fixed arguments for the target, one per line (newline-delimited) |
| `tests` | for record/verify | - | Path to `.test` files |
| `fixtures` | for record/verify | - | Path to fixtures directory |
| `config` | for run | - | Path to `smokepod.yaml` |
| `target-mode` | no | `shell` | `shell` or `process` |
| `fail-fast` | no | `false` | Stop on first failure |
| `timeout` | no | - | Per-command timeout (e.g. `30s`, `1m`) |
| `run` | no | - | Comma-separated section names |
| `json` | no | `false` | Output results as JSON (verify mode) |
| `install` | no | `true` | Download the CLI. Set `false` to use PATH. |
| `version` | no | `latest` | Smokepod version to install |

### Verify on multiple platforms

```yaml
jobs:
  smoke-test:
    strategy:
      matrix:
        os: [ubuntu-latest, macos-latest, windows-latest]
        include:
          - os: ubuntu-latest
            target: /bin/sh
          - os: macos-latest
            target: /bin/sh
          - os: windows-latest
            target: cmd.exe
    runs-on: ${{ matrix.os }}
    steps:
      - uses: actions/checkout@fbc6f3992d24b796d5a048ff273f7fcc4a7b6c09
        with:
          persist-credentials: false
      - uses: peteretelej/smokepod@0a03e7d03b8d6bf6f8da2c51cdb4d48305a1a0f2
        with:
          mode: verify
          version: v1.2.0
          target: ${{ matrix.target }}
          tests: tests/
          fixtures: fixtures/
```

On Windows, use `cmd.exe` or `powershell` as the target instead of `/bin/sh`.

### Pass fixed arguments to the target

```yaml
- uses: peteretelej/smokepod@0a03e7d03b8d6bf6f8da2c51cdb4d48305a1a0f2
  with:
    mode: verify
    version: v1.2.0
    target: /bin/bash
    target-args: |
      --norc
      --noprofile
    tests: tests/
    fixtures: fixtures/
```

Each line in `target-args` becomes a separate argument.

### Record fixtures in CI

```yaml
- uses: peteretelej/smokepod@0a03e7d03b8d6bf6f8da2c51cdb4d48305a1a0f2
  with:
    mode: record
    version: v1.2.0
    target: /bin/bash
    tests: tests/
    fixtures: fixtures/
```

### Run Docker smoke tests

```yaml
- uses: peteretelej/smokepod@0a03e7d03b8d6bf6f8da2c51cdb4d48305a1a0f2
  with:
    mode: run
    version: v1.2.0
    config: smokepod.yaml
    fail-fast: 'true'
```
