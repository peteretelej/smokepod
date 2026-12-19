# Add checks to an existing project

Keep the original tests, fixtures, manifest, YAML and tool pins together.
Use a separate directory for JSON cases. You can adopt one command at a
time without rewriting the old suite.

## Choose the right command

| Behavior you need | Keep or add |
| --- | --- |
| Literal arguments, exact bytes, file effects or an MCP session | [`check`](reference/check.md) with a JSON suite |
| Shell interpolation, pipes, redirects, per-file directives or normalization | [`verify`](reference/test-format.md) with the existing transcript and fixtures |
| A custom JSON-RPC `exec` target, including sandbox parity | [Process mode](sandboxes.md) with its existing shim and `verify --mode process` |
| A Docker CLI test or Playwright browser test | [`run`](reference/config-reference.md) with the project's YAML |

Run `smokepod run smokepod.yaml` from [cli-docker](../examples/cli-docker/)
or [playwright](../examples/playwright/) with the example prerequisites.
Keep the [sandbox battery](../examples/sandbox-conformance/) in its
original environment. Testing sandbox parity does not establish isolation.

## Port a case by hand

The [demo](../examples/evals/demo/) includes both formats. On a POSIX
host with executable LF scripts, start in `examples/evals/demo` with
a trusted build of this revision on PATH.

```sh
smokepod verify --target ./app.sh --tests tests --fixtures fixtures --json
smokepod check --suite suite.json --target ./app.sh
smokepod check --suite suite.json --target ./app_candidate.sh --case usage
```

The first two commands pass. The last exits 1 because the usage text
changed. In the transcript, `"$SMOKEPOD_TARGET" nope` runs through a
shell. In the [JSON suite](../examples/evals/demo/suite.json) only
`["nope"]` goes in `args`. The executable comes from `--target`.
The case explicitly requires exit 1 and the entire usage line on stdout,
including its final newline. Shell syntax in an argument stays literal.

Choose the intended behavior independently. A recorded result may
contain the original bug. Include input files that must survive a
failure, then check a deliberately broken build. Use
[`draft`](reference/check.md#record-an-editable-draft) for an editable
proposal in a fresh location. Review every expectation before adopting
it. A draft never updates the active suite.

Keep existing jobs while you compare coverage. Switch the CLI,
[Action](reference/github-action.md), suite and [eval adapters](evals.md)
together for each new job. Use a trusted build that supports both
`check` and `reports`. The v1.2.0 CLI rejects `check --suite`.
The newer `check` rejects old transcripts, fixtures, manifests and YAML
with exit 2. Neither invocation converts tests. The new Action checks
its own CLI pins and command support before launching the target.

## Roll back to v1.2.0

If you used [v1.2.0](https://github.com/peteretelej/smokepod/releases/tag/v1.2.0),
retain the matching CLI and the [Action at its release commit](https://github.com/peteretelej/smokepod/commit/0a03e7d03b8d6bf6f8da2c51cdb4d48305a1a0f2).
Use a binary built by a trusted builder from that exact source revision,
or a v1.2.0 release binary checked against a previously trusted SHA-256
for its platform. Keep it in a protected directory first on a controlled
PATH. The wrapper pin alone leaves its installer defaulting to `latest`.

For a trusted legacy job with that binary already provisioned, use the
original working directory and input paths.

```yaml
- uses: peteretelej/smokepod@0a03e7d03b8d6bf6f8da2c51cdb4d48305a1a0f2
  with:
    mode: verify
    install: 'false'
    target: ./myapp
    tests: tests/
    fixtures: fixtures/
```

Restore the original workflow and adapter versions as a unit. Confirm the
CLI provenance, rerun `verify` against the untouched files and check both
the exit code and [legacy JSON fields](evals.md#the-verify---json-machine-contract).
The original Inspect example checks `passed` and `drift` without checking
the process status on valid JSON. Gate legacy evaluations on the actual
exit code as well, and only supply trusted artifact paths. Use the same
release's `run` for YAML. Keep the new suite separate for
subsequent investigation. Never re-record fixtures as part of rollback.
