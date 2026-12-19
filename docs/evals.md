# Grade an executable with promptfoo or Inspect

Use one reviewed [JSON suite](reference/check.md) for every candidate.
Each row of the [working example](../examples/evals/) runs the candidate
once per case. The reference passes three cases. A changed version and
usage message fail independently, even though the candidate's exit
codes are correct. Direct checks need no model or Python runtime.

## Configure the adapters

Keep [the shared module](../examples/evals/smokepod_eval.py) one level
above the adapter directories. Use Python 3.10 or newer and set
`SMOKEPOD_CLI` to the absolute path of a trusted native CLI with
`check` and `reports`. The adapters never choose a program from
provider output or a model answer.

Set these values in promptfoo test `vars` or Inspect sample `metadata`.
Relative paths start at the directory containing the adapter.

| Key | Value |
| --- | --- |
| `smokepod_suite` | Required JSON suite file or directory |
| `smokepod_target` | Required executable path with a directory component |
| `smokepod_timeout` | Optional positive number of seconds up to 600, default 180 |

The [promptfoo assertion](../examples/evals/promptfoo/smokepod_assert.py)
uses [`get_assert(output, context)`](https://www.promptfoo.dev/docs/configuration/expected-outputs/python/)
and returns `pass`, numeric `score` and `reason`.
The [Inspect scorer](../examples/evals/inspect/smokepod_scorer.py)
returns an [asynchronous score](https://inspect.aisi.org.uk/custom-scorers.html)
with `CORRECT` or `INCORRECT`, the artifact path and an explanation.
It runs the CLI off the event loop and waits for teardown on cancellation.

## Interpret a score

1. Run `check --json` with the configured suite and executable. Keep
   the process status. Configuration and run errors always fail the row.
2. Require a version 1 report with a nonempty selection, one matching
   result per case and launch evidence. Pass the original bytes to
   `reports --json` so Smokepod can resolve the suite again and validate
   the evidence without running the target a second time.
3. Award 1 only when both processes exit 0, every case passes, the
   returned report matches and there are no errors. Missing, contradictory
   or legacy results score 0. On failure, inspect the case IDs, field
   differences and errors. Rerun `smokepod check` directly for details.

The deadline covers both processes. Allow the evaluator extra time for
cleanup. Unix termination allows 12 seconds for cooperative shutdown
before escalation. On Windows the target belongs to a job that terminates
on CLI loss. Each process has a 17 MiB stdout transport limit including
the collection envelope and a 64 KiB stderr limit. Explanations show
up to 2,048 characters.

Only use these adapters with trusted inputs on your host. Metadata can
select a program to execute. For user or model artifacts, independently
validate the artifact path and isolate execution, credentials, sources,
runner and results. Treat target output as untrusted data. Local evidence
validation relies on the trusted CLI's own target digest and architecture.
It cannot authenticate a forged report. For CI use an
[independent build identity and selection](reference/github-action.md).

## The `verify --json` machine contract

Existing transcript consumers can keep their original command and
fixtures. A matching snapshot can preserve a bug. The check adapters
do not consume this format. See [migration and rollback](migration.md).

`smokepod verify --json` prints one `Result` object as JSON on stdout
(human-readable progress goes to stderr) and exits nonzero when verification
failed. Reject a nonzero status, a false `passed`, missing output or drift.

Top level: `name`, `timestamp`, `duration`, `passed`, `summary{total,passed,failed,skipped,xfail,xpass}`,
`tests[]`, `changes[]` (first differing pair per failed section), and
`drift[]` (baseline files that changed after record). Graders must treat a
non-empty `drift[]` as failure, even when `passed` is true: `passed` reflects
section outcomes only, so baseline files tampered after record (no longer
matching the manifest) fail the run without failing any section.

Per failed command, `tests[].sections[].commands[]` carries everything a
grader needs to explain the failure:

| Field | Meaning |
| --- | --- |
| `section` (parent) | Section name from the `.test` file |
| `file` (parent) | Path of the `.test` file |
| `command` | The command text that ran |
| `line` | Line number of the command in the `.test` file |
| `expected` | Recorded value: the expected stdout or stderr text (trailing newline trimmed), or `exit N` when only the exit code diverged |
| `actual` | The candidate's value, same convention |
| `passed` | Always `false` for listed commands |
| `error` | The unified diff of every diverging stream |
| `tiers` | Per-field comparison outcome: `{stdout, stderr, exit}`, each `"match"` or `"mismatch"` |

Only failed commands are listed; passing sections emit `"commands": null`.
The `expected`/`actual` pair follows a stdout-then-stderr-then-exit
precedence (the first diverging field); `tiers` tells you precisely which
fields diverged, and `error` holds the full diff.

The contract is additive-only: new fields may appear, existing fields are
never renamed or removed. `verify --json --fail-fast` emits the same shape
with fewer sections (it stops early; it does not truncate fields).
