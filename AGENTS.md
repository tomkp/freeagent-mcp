# AGENTS.md

Notes for AI coding agents working on freeagent-mcp, an MCP server for FreeAgent written in Go. [docs/development.md](docs/development.md) explains the architecture.

## Commands

```sh
make build        # bin/freeagent-mcp
make lint         # gofmt and go vet
make test         # go test ./...
make docs         # regenerate docs/tools.md after changing tools
make docs-check   # CI's check that docs/tools.md matches the code
make vuln         # govulncheck
```

## Rules

- The server is read-only by default. Every tool that changes something needs the right gate (Write, Delete or Email), and raw fields from the model go through `checkFields`.
- FreeAgent's API docs are at https://dev.freeagent.com/docs. Records refer to each other by URL; tools take numeric IDs and categories take nominal codes.
- Don't add dependencies without asking.
- Never put real secrets, hostnames, account numbers or customer data in code, tests or fixtures.
- A setting the Claude Desktop bundle should offer goes in `cmd/gen-tool-docs/manifest.go`, in the manifest and the registry listing both. Keep `site/index.html` and the README saying the same things.
- Add a line under **Unreleased** in CHANGELOG.md for anything users will notice. Tool names, arguments, prompts and configuration variables are the public API, so mark changes to them **Breaking:**.
