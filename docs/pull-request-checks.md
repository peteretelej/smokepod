# Check a pull request

Run the proposed executable against the proposed suite on every pull request.
This answers “does this build do what the author says it should?” A second
job answers “which approved expectations would change if we shipped it?”
One Smokepod check takes one target and one suite. The project selects the
revisions, validates the evidence and decides how to handle differences.

| Run | Build | Suite and referenced files | Required result in this example |
| --- | --- | --- | --- |
| proposed | PR head | PR head | Every eligible case passes, including new cases |
| baseline | PR base | PR base | Every eligible case passes, establishing a usable baseline |
| comparison | PR head | Same immutable PR base suite | Complete evidence, with any mismatches listed for review |

For a GitHub `pull_request` event, select `github.event.pull_request.base.sha`
and `github.event.pull_request.head.sha` explicitly. The default checkout
can be a synthetic merge commit. Record both full commit IDs, the suite
path and its source commit, the target digest from the build, and the native
OS and architecture alongside each result. Keep distinct job and artifact
names for the three rows. If the base has no suite yet, label the comparison
unavailable and review the initial suite before adopting it as a baseline.
[GitHub pull request events](https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows#pull_request)

Give the proposed job its own dependencies. A previous failed Action
step in the same job makes GitHub's implicit `success()` false, even if
a later step's “suite changed” condition is true. A job that `needs` a
failed job is also normally skipped. Use sibling jobs (with
`strategy.fail-fast: false` if using a matrix). Reserve `if: always()` for
collecting outcomes and evidence. A collector must reject missing or
unsuccessful required work.
[GitHub status check functions](https://docs.github.com/en/actions/reference/workflows-and-actions/expressions#status-check-functions)

## Example with the CLI

For each row, have the project builder supply the executable and a receipt
binding its digest to the selected commit. Have the workflow supply the
suite including its referenced files from the indicated revision. Use the
same pinned CLI and platform for all three. The following are Bash job
steps. Each observation runs in a fresh directory with its selected target
at `./app`, suite at `suite/` and an empty output directory `evidence/`.

```sh
set -eu
status=0
{
  smokepod check --suite suite --target ./app --json --summary || status=$?
} > evidence/check.json
printf '%s\n' "$status" > evidence/check.exit
exit "$status"
```

Upload each row's evidence even on failure. Preserve its actual step
outcome. In a separate collector that always runs, validate each row
against a fresh copy of its selected suite and its own `expected.json`
from the builder. The [expected run list](reference/check.md#validate-a-set-of-reports)
declares the OS, architecture and target digest independently of the
report. Validate one row per call, even when two builds are byte-identical.

```sh
set -eu
grade=0
{
  smokepod reports --suite suite --expected expected.json \
    --report evidence/check.json --json --summary || grade=$?
} > validated.json
observed=$(cat evidence/check.exit)
case "$grade" in
  0) ;;
  1) test "$ROLE" = comparison || exit 1 ;;
  *) exit "$grade" ;;
esac
test "$observed" = "$grade"
```

Set `ROLE` from the trusted job plan to `proposed`, `baseline` or
`comparison`. Require success for setup, builds, uploads and validation.
Only the comparison check step may have a failure outcome paired with a
validated exit 1. In GitHub Actions, to make the collector's verdict the
comparison gate, apply `continue-on-error` **only to that observation
step**, inspect its original `steps.<id>.outcome`, and reconcile it with
the saved status. Require the proposed job and the collector as checks.
Cancellation, skipped work, an absent status, a missing or invalid report,
configuration errors (2) and run or delivery errors (3) all block a verdict.

When the baseline passes, each candidate mismatch on the same suite
identifies an approved expectation the base met. Read the comparison
report's `results[].differences` by case, variant and field. For example,
if both help cases change stdout, list both case IDs and the old and new
output evidence in the review. The collector summary is bounded, so retain
the full reports. Only expectations exercised by the suite are compared.
A project may require reviewer approval before accepting any difference.

An added case counts in **proposed**, even when the base suite passes on
both builds. An edited help expectation can pass there while **comparison**
still shows the old text changing. A removed case still runs in the base
suite. Review the suite diff, including removed assertions and fixture
changes. A proposed mismatch fails correctness even if a reviewer accepts
a different base-suite change.

## Use the released Action

For a CI system using the Action, this observation step replaces the
`smokepod check` call. Supply the reviewed Linux x64 CLI digest in the
protected variable shown. Use the [Action outputs](reference/github-action.md#read-a-failed-check)
`report-path` and `check-status` for collection. A path alone can exist
after report validation or summary delivery failed.

```yaml
- name: Check selected suite
  id: observed
  uses: peteretelej/smokepod@e804a641ef5c53a420803de2f28b4cb1199a65e2 # v1.4.0
  with:
    mode: check
    suite: suite
    target: ./app
    cli-version: '1.4.0'
    cli-sha256: ${{ vars.SMOKEPOD_LINUX_AMD64_SHA256 }}
```

Use the proposed suite only in its designated functional check. Protect the
base suite, referenced files, workflow, runner, CLI pins and collector
outside the PR's control. Build and run untrusted code without secrets.
A sibling job or a second checkout alone cannot isolate a running program
from the verifier's files or workflow commands. Enforce the
[runner isolation requirements](reference/github-action.md#protect-an-independent-check)
before using these results as independent evidence. Projects with additional
checks, such as MCP discovery or directory verification, must collect those
outcomes separately too.
