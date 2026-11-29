# Development

```sh
make build        # bin/freeagent-mcp
make test         # go test ./...
make lint         # gofmt and go vet
make docs         # regenerate docs/tools.md after changing tools
make docs-check   # CI's check that docs/tools.md matches the code
make vuln         # govulncheck: known vulnerabilities this code can reach
make dist         # release archives for every platform, in dist/
make bundle       # dist/freeagent-mcp.mcpb for Claude Desktop (needs a Mac)
make site         # serve the website in site/ locally
make shots        # redraw the README's pictures from the site's examples (needs Chrome and Pillow)
```

## Layout

| Path | What's there |
|---|---|
| `cmd/freeagent-mcp/` | The binary: `serve`, `setup` (`setup.go`), `login`, `status`, `healthcheck`, `version` |
| `cmd/gen-tool-docs/` | Generates `docs/tools.md` from the registered tools, and the MCP Bundle's `manifest.json` and the MCP Registry's `server.json` (`manifest.go`) |
| `internal/config/` | Environment variables to a `Config` |
| `internal/freeagent/` | The API client: OAuth (`auth.go`), requests, rate limiting and paging (`client.go`), dry runs and diffs (`dryrun.go`), JSON helpers (`format.go`) |
| `internal/freeagent/fatest/` | A mock FreeAgent API and OAuth server for tests |
| `internal/tools/` | The MCP tools, one file per area, plus the guard middleware (`guard.go`), confirmations (`confirm.go`), logging in from the assistant (`login.go`), access checks on request bodies and local files (`guards.go`), list arguments (`list.go`) and prompts (`prompts.go`) |
| `internal/update/` | The daily check for a newer release, reported by the login status tool and `status` |
| `internal/httpserver/` | Streamable HTTP with bearer auth and a Host/Origin allow-list |
| `packaging/` | The icon and the script that writes the Homebrew formula |
| `site/` | The website, published to GitHub Pages |

[CONTRIBUTING.md](../CONTRIBUTING.md) covers releasing and the website.

## How a tool call flows

1. The MCP SDK validates the arguments against the schema inferred from the tool's input struct (`jsonschema` tags become descriptions; `omitempty` makes an argument optional).
2. For a tool that changes things, `guardMiddleware` puts a `freeagent.Call` in the context. In a dry run the client stops every non-GET request and records it; GETs still go through, so an update can be previewed as a diff of the fetched record.
3. The handler builds the request. Records are referred to by URL in FreeAgent (`https://api.freeagent.com/v2/contacts/1`); tools take numeric IDs and turn them into URLs with `c.url` and `c.ref`, and summaries turn URLs back into IDs with `fa.ID`. Categories are referred to by nominal code (`fa.RefID`, which keeps leading zeros).
4. With `FREEAGENT_CONFIRM`, `add`'s wrapper first runs the handler as a dry run and returns an input request (a form showing the change) instead of a result. The client asks the user and calls the tool again with the answer, with the `requestState` the server signed; for clients older than protocol 2026-07-28 the SDK asks and calls again itself. On accept the handler runs for real, and the client refuses to send a first change that differs from the one previewed (`Call.Expect`).
5. The audit log records the call once it's done (a call still waiting for an answer isn't logged).

## Adding a tool

```go
add(c, Def{
	Toolset: "banking", Name: "freeagent_list_bank_feeds", Title: "List bank feeds",
	Description: "…what it does, when to use it, and which tools to call first…",
}, func(ctx context.Context, a struct {
	ListArgs
}) (any, error) {
	var res Obj
	if err := c.Client.Get(ctx, "/bank_feeds", nil, &res); err != nil {
		return nil, err
	}
	return a.result(fa.List(res, "bank_feeds")), nil
})
```

- Pick the gate: `Read`, `Write`, `Delete` or `Email`. A tool that changes something must not be `Read`.
- Run raw fields the model passes (`extra`, `changes`) through `c.checkFields`, which applies the email, delete and Direct Debit rules.
- Use `c.create`, `c.update` and `c.remove` for the usual shapes: they wrap bodies in the resource key and make dry runs show a useful preview.
- Mention other tools with `c.ifTool` when they may not be registered, so descriptions never point the model at a tool it can't call (`TestDescriptionsMentionOnlyRealTools` checks this).
- Add a test against the mock in `internal/tools/tools_test.go`, run `make docs`, and add a line to `CHANGELOG.md`.

## Testing against the FreeAgent sandbox

The unit tests use a mock API. To check the tools against the real thing, use FreeAgent's sandbox:

1. Sign up for a sandbox company at <https://signup.sandbox.freeagent.com/signup>, log in to it and **finish the setup steps** (FreeAgent's API gives odd errors until you do).
2. Create an app in the [Developer Dashboard](https://dev.freeagent.com) with the redirect URI `http://localhost:8976/callback`, and put its OAuth identifier and secret in `.env.sandbox` (gitignored).
3. Log in: `set -a; . ./.env.sandbox; set +a; go run ./cmd/freeagent-mcp login`.
4. `make sandbox-check` runs read-only checks of every area; `make sandbox-check-writes` also creates, changes and deletes test records (contacts, invoices and a payment, credit notes, estimates, bills and expenses with receipts, projects and time, a statement upload and explanations), then deletes them again (`-keep` leaves them). It refuses to write to anything but the sandbox and never emails anyone. Every call is recorded in `sandbox-check-report.json`.
