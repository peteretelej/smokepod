# Checking an import failure

From the repository root, build Smokepod and the native test command.
The explicit executable names below also work on Windows.

```sh
go build -o smokepod.exe ./cmd/smokepod
go build -o importer.exe ./pkg/smokepod/testdata/check
./smokepod.exe check --suite examples/check --target ./importer.exe
```

The command prints `pass import.missing`. The target exits 1 and prints
`missing input` followed by a newline on stderr. Smokepod exits 0 because
the suite requires both and the original six bytes in `report` survive.

Build a faulty variant that also truncates the file.

```sh
go build -ldflags="-X main.behavior=truncate" -o broken.exe ./pkg/smokepod/testdata/check
./smokepod.exe check --suite examples/check --target ./broken.exe --case import.missing
```

Expect exit 1. The difference for `files/report` shows `"saved\n"` and
`""`. To rerun, use the printed arguments with the same Smokepod binary.
Append `--json` for the [machine report](../../docs/reference/check.md).
