# Security

freeagent-mcp gives an AI model access to a company's accounts. This page explains what protects them and what doesn't.

## Threat model

- **The model can be wrong or misled.** It may misread a receipt, pick the wrong category, or follow instructions planted in data it reads (an invoice comment, a contact's name, a bank transaction description). Everything FreeAgent returns is data, not instructions, but a model can't always tell. So the server limits what any tool call can do, independent of what the model intends.
- **The MCP endpoint is an access point.** Over HTTP, anyone who can reach the port and present the bearer token can use every enabled tool.
- **The token file is a credential.** It holds a refresh token that grants the approving user's access to FreeAgent for years. The app's OAuth secret, which `setup` saves beside it, is needed to use that token.

## Permissions: FreeAgent's and freeagent-mcp's

FreeAgent's OAuth has **no scopes**. A login can do whatever the FreeAgent user who approved it can do, up to their [permission level](https://dev.freeagent.com/docs/introduction): Time, My Money, Contacts & Projects, Invoices, Estimates & Files, Bills, Banking, Tax, Accounting & Users, or Full.

freeagent-mcp adds its own switches on top:

| Switch | Off by default | What it covers |
|---|---|---|
| `FREEAGENT_ALLOW_WRITES` | ✔ | Every tool that creates or changes something. Off, those tools aren't registered, and the raw tool only sends GETs. |
| `FREEAGENT_ALLOW_DELETES` | ✔ | Delete tools; removing invoice, credit note and bill lines; any nested `_destroy` in `extra`, `changes` or raw bodies; DELETE in the raw tool. |
| `FREEAGENT_ALLOW_EMAIL` | ✔ | Emailing invoices, estimates and credit notes; scheduling an invoice to be emailed; turning on any `send_*` flag (FreeAgent's new-invoice, reminder and thank-you emails) in `extra`, `changes` or raw bodies; `send_email` and `mark_as_scheduled` in the raw tool. |

Always refused, whatever the switches: turning on Direct Debit (GoCardless) collection, and, in the raw tool, any write endpoint not on its allow-list, which leaves out users and permissions, payroll, taking Direct Debit payments and the filing status of tax returns.

These switches are enforced by freeagent-mcp, not FreeAgent. For a limit FreeAgent enforces, approve the app as a **dedicated FreeAgent user with a lower permission level**. For example, a *Banking* user can explain transactions and manage bills and invoices but can't reach accounting reports, tax returns or users.

## Safer writes

- By default (`FREEAGENT_CONFIRM=all`), every change waits for the user to accept it in a dialog of the MCP client, which shows the request and the fields it changes. The answer comes from the client, not the model, so a model that is wrong or misled can't approve its own changes. The answer is single-use and tied to the exact tool call and the requests it sends, signed with a key that lives only in the server's memory: a request that differs from what the user saw, or wasn't in the preview, isn't sent. Whether a change is a deletion or an email is decided by what it sends, not by the tool. Accepting a write can let further writes (not deletions or emails) go ahead for 15 minutes. See [Confirming changes](configuration.md#confirming-changes).
- Tools that change things take `dry_run: true`, which returns the request that would be sent (and, for an update, a diff of the fields it would change) without sending it.
- FreeAgent updates are partial: freeagent-mcp only sends the fields you asked to change, so nothing else on the record is touched.
- Tool annotations mark read-only, destructive and open-world (emailing) tools, so clients can ask before running them.
- `FREEAGENT_AUDIT_LOG` records every call of a tool that changes something: time, tool, arguments (with secrets, account numbers and file contents redacted), the requests sent and their status, and the outcome.

## Tokens and secrets

- There is no shared FreeAgent app: you create your own, and its secret stays on your machine. `freeagent-mcp setup` saves the identifier and secret to `app.json` with mode 0600, and only after a login with them has worked; Claude Desktop keeps the secret in the system keychain.
- The token file is written atomically with mode 0600 in a 0700 directory. Tool output never includes tokens; `freeagent_get_auth_status` reports only whether they exist and when they expire.
- Logins carry a random `state` that must come back with the code, and expire after 15 minutes, so a code from someone else's login can't be slipped in.
- Requests to FreeAgent never follow redirects, so the bearer token and client secret can't be sent anywhere but the configured `https://` URL.
- Attachments are downloaded from FreeAgent's signed file URLs without the bearer token.
- The only other place the server contacts is github.com, at most once a day, to learn the version of the latest release (`FREEAGENT_UPDATE_CHECK=false` stops it). That request carries no credentials, and the only thing taken from the answer is a version number of the form `1.2.3`.
- Error messages quoted from FreeAgent are stripped of control characters and quotes, so they can't pass for freeagent-mcp's own text.
- Bank account numbers and IBANs are masked to their last four digits in summaries.

## The HTTP server

- `MCP_AUTH_TOKEN` is required (at least 16 characters) and compared in constant time.
- `MCP_ALLOWED_HOSTS` checks `Host` and `Origin` against DNS rebinding.
- Bodies are capped at 16 MB, and the server is stateless.
- The Docker image is distroless, runs as a non-root user, and the compose file runs it read-only with all capabilities dropped.

## Local files

Reading and saving files is off unless `FREEAGENT_FILES_DIR` is set. Paths are resolved (including symlinks) and must stay inside it; the token file, the saved app and `/run/secrets` are always refused, and downloads never overwrite an existing file.
