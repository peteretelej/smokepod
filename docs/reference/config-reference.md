# Configuration Reference

Use YAML with `run` for containerized tests. For native executable checks,
use a [JSON suite](check.md). See [migration and rollback](../migration.md).

## Top-Level Fields

| Field | Type | Required | Default | Description |
|-------|------|----------|---------|-------------|
| `name` | string | yes | - | Name of the test suite |
| `version` | string | yes | - | Config version (must be `"1"`) |
| `settings` | object | no | see below | Global test settings |
| `tests` | array | yes | - | List of test definitions |

## Settings

| Field | Type | Default | Description |
|-------|------|---------|-------------|
| `timeout` | duration | `5m` | Global timeout for all tests |
| `parallel` | bool | `true` | Run tests in parallel |
| `fail_fast` | bool | `false` | Stop on first test failure |

Duration format: `30s`, `5m`, `1h30m`, etc. (Go duration syntax).

## Test Definition

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `name` | string | yes | Unique test name |
| `type` | string | yes | Test type: `cli` or `playwright` |
| `image` | string | cli: yes, playwright: no | Docker image to use |
| `file` | string | cli only | Path to `.test` file |
| `target` | string | no | Path to the target executable (overrides global target) |
| `target_args` | array | no | Fixed arguments passed to the target before each command |
| `mode` | string | no | Target mode: `shell` (default) or `process` |
| `run` | array | no | Specific sections to run (default: all) |
| `path` | string | playwright only | Path to Playwright project |
| `args` | array | no | Pass-through arguments |

The `target_args` field is a list of strings. Each entry becomes a separate argument to the target executable. Only valid for `cli` tests with a non-empty `target`.

```yaml
- name: api-smoke
  type: cli
  image: curlimages/curl:latest
  file: tests/api.test
  target: /bin/bash
  target_args: ["--norc", "--noprofile"]
```

## CLI Test Fields

```yaml
- name: api-smoke
  type: cli
  image: curlimages/curl:latest
  file: tests/api.test        # path to .test file (required)
  run: [health, version]      # optional: specific sections
```

## Playwright Test Fields

```yaml
- name: e2e-suite
  type: playwright
  path: ./e2e                 # path to playwright project (required)
  image: mcr.microsoft.com/playwright:v1.40.0-jammy  # optional
  args: ["--grep", "@smoke"]  # optional pass-through args
```

Default Playwright image: `mcr.microsoft.com/playwright:latest`

## Full Example

```yaml
name: myapp-smoke
version: "1"

settings:
  timeout: 10m
  parallel: true
  fail_fast: false

tests:
  - name: api-health
    type: cli
    image: curlimages/curl:latest
    file: tests/api.test
    run: [health]

  - name: api-full
    type: cli
    image: curlimages/curl:latest
    file: tests/api.test

  - name: e2e-smoke
    type: playwright
    path: ./e2e
    args: ["--grep", "@smoke"]

  - name: e2e-full
    type: playwright
    path: ./e2e
    image: mcr.microsoft.com/playwright:v1.45.0-jammy
```

## Validation Rules

1. `name` is required at both top level and for each test
2. `version` must be `"1"`
3. `type` must be `cli` or `playwright`
4. CLI tests require `image` and `file`
5. Playwright tests require `path`
6. Paths are resolved relative to the config file location

## Record and Verify Commands

The `record` and `verify` commands operate on `.test` files directly without a YAML config.

### Record

```bash
# npx
npx smokepod record --target /bin/bash --tests tests/ --fixtures fixtures/

# Go-installed binary
smokepod record --target /bin/bash --tests tests/ --fixtures fixtures/
```

| Flag | Required | Default | Description |
|------|----------|---------|-------------|
| `--target` | yes | - | Path to the target executable |
| `--target-arg` | no | - | Fixed argument for the target (repeatable) |
| `--tests` | yes | - | Path to `.test` files |
| `--fixtures` | yes | - | Output directory for fixtures |
| `--update` | no | `false` | Overwrite existing fixtures |
| `--indent` | no | `2` | JSON indent: `2`, `4`, or `tab` |
| `--timeout` | no | `30s` | Per-command timeout |
| `--run` | no | all | Comma-separated section names |
| `--allow-empty` | no | `false` | Allow empty test discovery (no .test files found) |

Each `--target-arg` appends one argument. For example:

```bash
smokepod record --target /bin/bash --target-arg --norc --target-arg --noprofile \
  --tests tests/ --fixtures fixtures/
```

Recording is refused in CI environments (when `CI` env var is set) unless `--update` is passed.

Every recording run also writes `manifest.json` into the fixtures directory with SHA-256 hashes of the `.test` files and fixtures. See [test-format.md](test-format.md#baseline-protection-manifest) for how the manifest protects baselines.

### Verify

```bash
# npx
npx smokepod verify --target ./my-shell --tests tests/ --fixtures fixtures/

# Go-installed binary
smokepod verify --target ./my-shell --tests tests/ --fixtures fixtures/
```

| Flag | Required | Default | Description |
|------|----------|---------|-------------|
| `--target` | yes | - | Path to the target executable |
| `--target-arg` | no | - | Fixed argument for the target (repeatable) |
| `--tests` | yes | - | Path to `.test` files |
| `--fixtures` | yes | - | Path to fixtures directory |
| `--mode` | no | `shell` | Target mode: `shell` or `process` |
| `--fail-fast` | no | `false` | Stop on first failure |
| `--timeout` | no | `30s` | Per-command timeout |
| `--json` | no | `false` | Output results as JSON |
| `--run` | no | all | Comma-separated section names |
| `--allow-empty` | no | `false` | Allow empty test discovery (no .test files found) |
| `--repeat` | no | `1` | Run every section k times; all runs must match to pass |
| `--legacy-framing` | no | `false` | Process mode: speak the old JSONL protocol (removed in the next release) |

Verification requires a `manifest.json` in the fixtures directory (written by `record`). Verify fails when fixtures or `.test` files changed after recording, naming the drifted files.

### Update

Review and accept baseline changes by re-recording the affected fixtures:

```bash
smokepod update --target /bin/bash --tests tests/ --fixtures fixtures/
```

| Flag | Required | Default | Description |
|------|----------|---------|-------------|
| `--target` | yes | - | Path to the target executable |
| `--target-arg` | no | - | Fixed argument for the target (repeatable) |
| `--tests` | yes | - | Path to `.test` files |
| `--fixtures` | yes | - | Path to fixtures directory |
| `--mode` | no | `shell` | Target mode: `shell` or `process` |
| `--timeout` | no | `30s` | Per-command timeout |
| `--all` | no | `false` | Re-record every fixture, not only drifted ones |
| `--yes` | no | `false` | Apply without interactive confirmation (for scripts and agents) |
| `--indent` | no | `2` | JSON indent for rewritten fixtures: `2`, `4`, or `tab` |

`update` re-records the fixtures whose content drifted from the manifest, renders old-vs-new output per section, and rewrites fixtures plus manifest only after explicit approval. Without approval (non-interactive input, no `--yes`) nothing is changed and the exit code is non-zero. `update` always refuses in CI environments; CI baseline changes go through reviewed PRs.

### Probe

Self-test that tamper detection is active in your setup:

```bash
smokepod probe --target /bin/bash --tests tests/ --fixtures fixtures/
```

| Flag | Required | Default | Description |
|------|----------|---------|-------------|
| `--target` | yes | - | Path to the target executable |
| `--target-arg` | no | - | Fixed argument for the target (repeatable) |
| `--tests` | yes | - | Path to `.test` files |
| `--fixtures` | yes | - | Path to fixtures directory |
| `--mode` | no | `shell` | Target mode: `shell` or `process` |
| `--timeout` | no | `30s` | Per-command timeout |

`probe` copies the fixture set to a temporary directory, perturbs one recorded value, and runs the verify path against the copy. It exits 0 with `protection verified` when detection works, and non-zero when verify fails to catch the tampering. The real fixtures are never modified.

### Target Modes

- **shell** (default): Executes commands via the target executable using `target ...target_args -c <command>`. The target must accept `-c` to run a command string. Best for recording from `/bin/bash` or `/bin/sh` and verifying against custom shells.
- **process**: Runs the target executable directly (`target ...target_args`) and communicates via newline-delimited JSON-RPC 2.0 on stdin/stdout. The target process receives `{"jsonrpc":"2.0","id":1,"method":"exec","params":{"command":"..."}}` and responds with `{"jsonrpc":"2.0","id":1,"result":{"stdout":"...","stderr":"...","exit_code":0}}`. No shell wrapping is applied.

  Compatibility: `smokepod verify --legacy-framing` temporarily restores the pre-JSON-RPC protocol (`{"command":"..."}` / `{"stdout","stderr","exit_code"}`); it is removed in the next release. See [troubleshooting](../troubleshooting.md#process-mode-framing-changed-v120).

## Command-Line Overrides

Settings can be overridden via CLI flags:

```bash
npx smokepod run config.yaml --timeout=2m --fail-fast --sequential
```

| Flag | Overrides |
|------|-----------|
| `--timeout` | `settings.timeout` |
| `--fail-fast` | `settings.fail_fast` |
| `--sequential` | `settings.parallel` (sets to false) |
