# Changelog

All notable changes to this project are documented here. Tool names, arguments, prompts and configuration variables are the public API.

## Unreleased

### Added

- First version: an MCP server for FreeAgent with 90 tools in 11 toolsets (account, reference, contacts, invoices, estimates, bills, expenses, banking, projects, accounting, raw) and 7 prompts.
- OAuth 2.0 login (`freeagent-mcp login`, or the `freeagent_start_auth` and `freeagent_complete_auth` tools) with rotating refresh tokens saved atomically and refreshed under a cross-process lock; production and sandbox.
- Read-only by default, with `FREEAGENT_ALLOW_WRITES`, `FREEAGENT_ALLOW_DELETES` and `FREEAGENT_ALLOW_EMAIL` switches enforced in request bodies and the raw API tool; `dry_run` previews with diffs; JSON Lines audit log.
- Client-side rate limiting (120 requests a minute) and retries on `429` with `Retry-After`.
- stdio and Streamable HTTP transports with bearer auth, a Host/Origin allow-list and a health endpoint; Docker image and compose file.

### Changed

- The experimental TypeScript port moved to a repository of its own, [freeagent-mcp-ts](https://github.com/tomkp/freeagent-mcp-ts).

### Fixed

- List tools with `all=true` now fetch every page. Against the real API they stopped after the first 100 results without marking the result truncated, because FreeAgent's `Link` header writes `rel='next'` with single quotes, not the double quotes its docs show. Single-page lists now return `next_page` too. If the `Link` header is missing, paging also continues while `X-Total-Count` says there are more.
- The email tools' `to` and `from` arguments no longer have to be dates, so invoices, credit notes and estimates can be emailed to an address you give.
- Creating or updating a project no longer sends an empty `hours_per_day`, and updating a timeslip or an expense no longer sends an empty `hours` or `mileage`. These could clear the values in FreeAgent, and stopped "nothing to change" from being reported.
