# Smokepod

Smokepod runs snapshot tests for command-line tools. Record stdout, stderr, and exit codes before a refactor, then check what changed.

[![CI](https://github.com/peteretelej/smokepod/actions/workflows/ci.yml/badge.svg)](https://github.com/peteretelej/smokepod/actions/workflows/ci.yml)
[![npm](https://img.shields.io/npm/v/smokepod)](https://www.npmjs.com/package/smokepod)
[![Go Reference](https://pkg.go.dev/badge/github.com/peteretelej/smokepod.svg)](https://pkg.go.dev/github.com/peteretelej/smokepod)

## Quick start

Record a command your users rely on. Substitute your executable and its arguments.

```sh
npx smokepod init --target ./myapp --probe "greet world"
```

`init` also tries `--help` and `--version`. Check the recorded output for bugs, then commit `tests/smoke.test` and `fixtures/` together.

Check the new build against that baseline.

```sh
npx smokepod verify --target ./myapp --tests tests --fixtures fixtures
```

In the [greeting example](examples/agent-refactor/), the unit test checks for the name and passes. `verify` catches the missing punctuation and exits with code 1.

```diff
-Hello, world!
+Hello world
```

Fix unexpected changes in the CLI. For intentional changes, rerun all recorded commands and review the diff before accepting the new baseline.

```sh
npx smokepod update --all --target ./myapp --tests tests --fixtures fixtures
```

## Install

Use `npx` as above, or install Smokepod with npm or Go.

```sh
npm install --save-dev smokepod
# or
go install github.com/peteretelej/smokepod/cmd/smokepod@latest
```

[Documentation](docs/README.md) · [Examples](examples/README.md) · [Coding agents](docs/agent-integration.md) · [GitHub Actions](docs/reference/github-action.md) · [Contributing](CONTRIBUTING.md) · [Apache 2.0](LICENSE)
