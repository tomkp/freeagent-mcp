# Security policy

freeagent-mcp handles a company's accounts and a login that can change them, so reports are taken seriously. [docs/security.md](docs/security.md) describes the threat model and what the server does and doesn't protect.

## Reporting a vulnerability

Please report it privately, not in a public issue: open the repository's **Security** tab and choose **Report a vulnerability** ([direct link](https://github.com/tomkp/freeagent-mcp/security/advisories/new)).

Say what you found, how to reproduce it and which version or commit you used. **Don't include real data**: no tokens, OAuth secrets, company or customer names, amounts or account numbers. FreeAgent's sandbox reproduces most things without any.

This is a project maintained in spare time. Expect a reply within a week, and a fix or a plan for one as soon as is practical after that.

## What counts

- A change, deletion or email reaching FreeAgent with its switch off (`FREEAGENT_ALLOW_WRITES`, `FREEAGENT_ALLOW_DELETES`, `FREEAGENT_ALLOW_EMAIL`), through a tool, a request body or the raw API tool.
- A change being sent without the user accepting it when `FREEAGENT_CONFIRM` says it should be asked about, or a request being sent that differs from the one shown.
- A token, the OAuth secret or `MCP_AUTH_TOKEN` being logged, returned by a tool, or sent anywhere other than the configured FreeAgent host.
- Getting past the HTTP server's bearer token or its Host and Origin checks.
- A tool reading or writing files outside `FREEAGENT_FILES_DIR`, or the files that hold credentials.
- A login being completed with a code from a login this server didn't start.
- Anything the raw API tool is meant never to reach (users and permissions, payroll, Direct Debit collection, the filing status of tax returns) being reached.

A model being misled by text in an invoice, a contact or a bank transaction is a limit of the approach, described in the threat model, rather than a vulnerability here, unless it gets a change past the switches or the confirmation. Problems in FreeAgent's own API or services should go to FreeAgent.

## Supported versions

Fixes go into the latest release only.
