# Restore an older file through MCP

Point the checker at an existing Largefile 2.0.0 stdio server.
From the repository root, adjust the executable path for your system.

```sh
smokepod check --suite examples/mcp --target ./largefile-mcp
```

On Windows include `.exe`. The case edits a private `price.txt` twice.
After a restart the server must restore the first backup, which contains
`price=1`. Remove `"backup_id": {"ref":"first"}` and the preceding comma
in a copy to try the failure. Restoring the newest backup gives `price=2`
and fails both the step and final file assertions.

The tool names, arguments and text captures belong to this server.
See the [MCP case format](../../docs/reference/check.md#mcp-sessions).
