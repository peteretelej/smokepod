# Grade two builds against one suite

[The suite](demo/suite.json) checks a greeting, a version string and
usage after an invalid command. The last case expects exit 1. Both
scripts use `/bin/sh` and need LF line endings and executable permission.
Use a trusted CLI from this revision. Run these commands from
`examples/evals` with the CLI on PATH.

```sh
smokepod check --suite demo/suite.json --target ./demo/app.sh
smokepod check --suite demo/suite.json --target ./demo/app_candidate.sh
smokepod check --suite demo/suite.json --target ./demo/app_candidate.sh --case version --json
smokepod check --suite demo/suite.json --target ./demo/app_candidate.sh --case usage --json
```

The first command exits 0. Each of the next three exits 1.
The candidate prints `app 2.0` instead of `app 1.0` and replaces
`greet|version` with `<command>` in the usage line. The greeting passes.

## Native builds including Windows

From the same directory with Go 1.27, build both versions without a shell
interpreter. The filenames below work across platforms.

```sh
go build -o demo/app.exe ./demo/native
go build -ldflags="-X main.version=2.0" -o demo/app_candidate.exe ./demo/native
smokepod check --suite demo/suite.json --target ./demo/app.exe
smokepod check --suite demo/suite.json --target ./demo/app_candidate.exe
```

The expected results are the same. For the evaluators, replace the two
`.sh` target suffixes with `.exe` in [promptfoo.yaml](promptfoo/promptfoo.yaml)
and [eval.py](inspect/eval.py) when using these builds.

## Run the evaluators

With Python 3.10 or newer and the chosen framework available, set
`SMOKEPOD_CLI` to your trusted CLI's absolute path. In a POSIX shell
with the CLI first on a trusted PATH, start from `examples/evals`.

```sh
export SMOKEPOD_CLI="$(command -v smokepod)"
(cd promptfoo && promptfoo eval -c promptfoo.yaml)
(cd inspect && inspect eval eval.py)
```

Each example uses two explicit targets and no model. Expect one passing
row and one deliberate failure with both differences. The adapters
share [smokepod_eval.py](smokepod_eval.py). Keep that layout when
copying them. See [adapter settings and safety](../../docs/evals.md)
before using your own artifacts.

The older `demo/tests` and `demo/fixtures` remain available for the
[legacy workflow](../../docs/migration.md).
