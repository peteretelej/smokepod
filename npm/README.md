# smokepod

`smokepod` on npm is a thin wrapper around the native Smokepod binaries published on GitHub releases. The package does not reimplement the CLI in JavaScript; it uses platform-specific optional dependencies to install the correct binary for your OS and architecture.

## Install

```bash
npm install --save-dev smokepod
```

or:

```bash
pnpm add -D smokepod
```

npm automatically installs only the binary matching your platform from the `@peteretelej/smokepod-*` packages.

## Supported platforms

- Linux `x64` and `arm64`
- macOS `x64` and `arm64`
- Windows `x64` and `arm64`

## Override binary with `SMOKEPOD_BINARY`

If you need to use a local binary instead of the platform package:

```bash
SMOKEPOD_BINARY=/absolute/path/to/smokepod npx smokepod run config.yaml
```

## Usage

Use a pinned package and matching binary that support `check`.
Confirm with `smokepod check --help` in the package environment.
Version 1.2.0 predates JSON suites. To try the feature from source,
point `SMOKEPOD_BINARY` at a trusted build of this revision.

With a reviewed `smoke/suite.json` and a built target, add a script
(use the full filename including `.exe` on Windows).

```json
{
  "scripts": {
    "smoke": "smokepod check --suite smoke --target ./myapp"
  }
}
```

Keep `smokepod run smokepod.yaml` for existing Docker and Playwright jobs.

## More documentation

- [JSON suites and reports](https://github.com/peteretelej/smokepod/blob/main/docs/reference/check.md)
- [Migration and rollback](https://github.com/peteretelej/smokepod/blob/main/docs/migration.md)
- [Full documentation on GitHub](https://github.com/peteretelej/smokepod)
- [Agent integration](https://github.com/peteretelej/smokepod/blob/main/docs/agent-integration.md) - guardrail skill, hook recipes, and an AGENTS.md contract
- [Troubleshooting](https://github.com/peteretelej/smokepod/blob/main/docs/troubleshooting.md)
- [Configuration reference](https://github.com/peteretelej/smokepod/blob/main/docs/reference/config-reference.md)

## Local development

- `cd npm && npm test`
- `cd npm && npm pack`

The checked-in `0.0.0-dev` version is source-control-only. The release workflow rewrites it from the Git tag before `npm publish`.
