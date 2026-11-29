# Changelog

All notable changes to this project are documented here. Tool names, arguments, prompts and configuration variables are the public API.

## Unreleased

## 0.1.2 - 2026-11-29

### Added

- The server says when a newer release exists. `freeagent-mcp status` and the `freeagent_get_auth_status` tool now give the server's `version` and, when there is a newer one, `update_available` with how to update the way it was installed (the bundle to download for Claude Desktop, `brew upgrade` for Homebrew). It finds out by asking github.com for the latest release at most once a day, without credentials or anything about you; `FREEAGENT_UPDATE_CHECK=false` switches that off. Nothing updates itself.

## 0.1.1 - 2026-11-29

### Fixed

- Claude Desktop lists the extension's settings in a sensible order: the app's identifier and secret first, then the sandbox, **Allow changes** and the two switches that need it. They were in alphabetical order of their internal names.

## 0.1.0 - 2026-11-29

### Added

- First version: an MCP server for FreeAgent with 90 tools in 11 toolsets (account, reference, contacts, invoices, estimates, bills, expenses, banking, projects, accounting, raw) and 8 prompts.
- OAuth 2.0 login (`freeagent-mcp login`, or the `freeagent_start_auth` and `freeagent_complete_auth` tools) with rotating refresh tokens saved atomically and refreshed under a cross-process lock; production and sandbox.
- Read-only by default, with `FREEAGENT_ALLOW_WRITES`, `FREEAGENT_ALLOW_DELETES` and `FREEAGENT_ALLOW_EMAIL` switches enforced in request bodies and the raw API tool; `dry_run` previews with diffs; JSON Lines audit log.
- Client-side rate limiting (120 requests a minute) and retries on `429` with `Retry-After`.
- stdio and Streamable HTTP transports with bearer auth, a Host/Origin allow-list and a health endpoint; Docker image and compose file.
- Changes wait for your go-ahead: with writes on, the server shows each change in a dialog of the MCP client (the request and the fields it changes, the record a deletion removes, the email it sends) and only sends it if you accept. The answer comes from the client, not the model, can only be used once, and is tied to the exact requests shown. Writes can be allowed for 15 minutes at a time. `FREEAGENT_CONFIRM` (`all` by default, `none`, or `writes`, `deletes` and `email`) chooses what asks; clients that can't ask can't make those changes.
- The `review_guessed_explanations` prompt checks the bank transactions FreeAgent explained itself and marked for review: the category and VAT of each guess, judged on its merits rather than by last month's explanation, then approves or corrects them.
- `freeagent_start_auth` listens for FreeAgent's redirect, so a login from the assistant finishes by itself once you click **Approve**. MCP clients that can open links show the link themselves, so it doesn't pass through the model. `freeagent_complete_auth` is only needed when the redirect can't reach the server.
- `freeagent-mcp setup` takes you from a fresh install to a working server: it asks for your FreeAgent app's OAuth identifier and secret, logs in with them, saves them to `~/.config/freeagent-mcp/app.json` (readable only by you) once the login has worked, and offers to add the server to Claude Code. The server reads the saved app when neither `FREEAGENT_CLIENT_ID` nor `FREEAGENT_CLIENT_SECRET` is set. The file tools refuse it, as they do the token file.
- An MCP Bundle, `freeagent-mcp.mcpb`, that Claude Desktop installs with a double-click on macOS and Windows. Its settings hold the app's identifier and secret and the switches for the sandbox, changes, deleting and emailing.
- Releases: binaries for macOS, Linux and Windows, a multi-arch image at `ghcr.io/tomkp/freeagent-mcp`, a Homebrew formula (`brew install tomkp/tap/freeagent-mcp`) and a listing in the MCP Registry as `io.github.tomkp/freeagent-mcp`.
- The server suggests a chart for questions about how something has changed or how things compare, in assistants that can draw one.
- A binary built without a version set (`go install ...@v1.2.3`) reports the module's version.

### Fixed

- List tools with `all=true` now fetch every page. Against the real API they stopped after the first 100 results without marking the result truncated, because FreeAgent's `Link` header writes `rel='next'` with single quotes, not the double quotes its docs show. Single-page lists now return `next_page` too. If the `Link` header is missing, paging also continues while `X-Total-Count` says there are more.
- The email tools' `to` and `from` arguments no longer have to be dates, so invoices, credit notes and estimates can be emailed to an address you give.
- Creating or updating a project no longer sends an empty `hours_per_day`, and updating a timeslip or an expense no longer sends an empty `hours` or `mileage`. These could clear the values in FreeAgent, and stopped "nothing to change" from being reported.
