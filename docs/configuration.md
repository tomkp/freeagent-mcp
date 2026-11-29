# Configuration

freeagent-mcp is configured through environment variables. In Claude Desktop the extension's settings set the common ones for you, and `freeagent-mcp setup` saves the app's identifier and secret to a file so a client needs none at all. With Docker Compose, put them in `.env`; copy [`example.env`](../example.env) to get started. Any variable can also be read from a file by adding `_FILE` to its name (for Docker secrets), such as `FREEAGENT_CLIENT_SECRET_FILE=/run/secrets/freeagent_secret`.

The server checks the configuration at startup and exits with a clear message if something is wrong, such as `FREEAGENT_ALLOW_DELETES=true also requires FREEAGENT_ALLOW_WRITES=true`. It starts without a login, though: tools then explain how to log in.

## FreeAgent API and login

| Variable | Default | Description |
|---|---|---|
| `FREEAGENT_CLIENT_ID` | the app saved by `setup`; **required to log in** | The OAuth identifier of your app in the [FreeAgent Developer Dashboard](https://dev.freeagent.com). |
| `FREEAGENT_CLIENT_SECRET` | the app saved by `setup`; **required to log in** | The app's OAuth secret. FreeAgent needs it for every token request (sent with HTTP Basic). |
| `FREEAGENT_SANDBOX` | `false` | Use the sandbox (`https://api.sandbox.freeagent.com/v2`). Sandbox apps only work against the sandbox, and production apps only against production. The default token file is then `tokens-sandbox.json`, so the two logins don't mix. |
| `FREEAGENT_REDIRECT_URI` | `http://localhost:8976/callback` | Where FreeAgent sends the browser after you click **Approve**. It must be one of your app's redirect URIs. |
| `FREEAGENT_LOGIN_LISTEN` | the redirect URI's port on `127.0.0.1` (`0.0.0.0:8976` in the image) | The address `freeagent-mcp login` and the `freeagent_start_auth` tool listen on to catch the redirect. They only accept the redirect for the login they started (the `state` must match) and stop when the login finishes or after 15 minutes. |
| `FREEAGENT_TOKEN_FILE` | `~/.config/freeagent-mcp/tokens.json` (`/data/tokens.json` in the image) | Where tokens are saved, readable only by the server's user. It must be writable and survive restarts. If `XDG_CONFIG_HOME` is set, the default is under it. |
| `FREEAGENT_REFRESH_TOKEN` | | A refresh token to start from instead of logging in. It's saved to the token file and replaced as it rotates; a different value later takes over again. |
| `FREEAGENT_ACCESS_TOKEN` | | A fixed access token, used until FreeAgent rejects it (they last an hour). Handy for a quick test. |
| `FREEAGENT_API_URL` | production or sandbox | The API root. Must be `https://` (plain `http://` only for a loopback host such as a local mock). |
| `FREEAGENT_AUTH_URL` | `FREEAGENT_API_URL` | Where `/approve_app` and `/token_endpoint` live. |
| `FREEAGENT_TIMEOUT_MS` | `30000` | Timeout for each request to FreeAgent. |

### The saved app

`freeagent-mcp setup` asks for the identifier and secret, logs in with them, and then saves them to `~/.config/freeagent-mcp/app.json` (`app-sandbox.json` with `FREEAGENT_SANDBOX=true`; under `XDG_CONFIG_HOME` if that is set), readable only by you. The server reads that file when **neither** `FREEAGENT_CLIENT_ID` nor `FREEAGENT_CLIENT_SECRET` is set, so a client started without any variables still works. If either is set, the environment is used and the file is ignored. Delete the file to forget the app.

### How login works

1. `freeagent-mcp login` or `freeagent-mcp setup` (or the `freeagent_start_auth` tool) gives you a link to FreeAgent's `approve_app` page. MCP clients that can open links (URL-mode elicitation, such as Claude Code) show it to you themselves, so the link never passes through the model; otherwise the assistant passes it on.
2. You log in to FreeAgent and click **Approve**. FreeAgent redirects the browser to `FREEAGENT_REDIRECT_URI` with a one-time code.
3. The server catches the redirect on `FREEAGENT_LOGIN_LISTEN` (or you paste the URL from the address bar into the terminal, or the assistant passes it to `freeagent_complete_auth`), checks its `state`, and exchanges the code for an access token (valid for an hour) and a refresh token.
4. Tokens are saved to the token file. When the access token expires, the server refreshes it; FreeAgent returns a new refresh token each time, which is saved before the new access token is used. Refreshes are serialised within the process and, with a lock file, across processes sharing the token file.

The login has the permissions of the FreeAgent user who approved it: FreeAgent's OAuth has no scopes. See [Security](security.md).

`freeagent-mcp status` (or the `freeagent_get_auth_status` tool) shows the login without revealing any tokens.

## What the assistant may do

| Variable | Default | Description |
|---|---|---|
| `FREEAGENT_ALLOW_WRITES` | `false` | Register tools that create or change records. |
| `FREEAGENT_ALLOW_DELETES` | `false` | Also register tools that delete records, and allow removing invoice and bill lines. Needs writes. |
| `FREEAGENT_ALLOW_EMAIL` | `false` | Also register the tools that email invoices, estimates and credit notes, and allow scheduling invoice emails and turning on FreeAgent's new-invoice, reminder and thank-you emails. Needs writes. |
| `FREEAGENT_TOOLSETS` | `all` | Comma-separated toolsets to expose: `account`, `reference`, `contacts`, `invoices`, `estimates`, `bills`, `expenses`, `banking`, `projects`, `accounting`, `raw`. `all` means every toolset except `raw`; add it by name (`all,raw`). Fewer tools keep the model's context small. |
| `FREEAGENT_FILES_DIR` | | A directory tools may read files from (`file_path` for receipts and statements) and save downloads to (`save_to`). Unset, both are refused and files travel as base64. |
| `FREEAGENT_CONFIRM` | `all` | Which changes wait for your go-ahead in a dialog of the MCP client: `all`, `none`, or a comma-separated list of `writes`, `deletes` and `email`. See [Confirming changes](#confirming-changes). |
| `FREEAGENT_AUDIT_LOG` | | Log every call of a tool that changes something as JSON Lines: an absolute file path (created with mode 0600) or `stderr`. Dry runs are logged too, marked `"dry_run": true`. Secrets and file contents are redacted. |
| `FREEAGENT_RAW_ALLOWED_PATHS` | | Limit the raw API tool to these path prefixes, such as `/stock_items,/capital_assets`. |
| `FREEAGENT_RAW_READ_ONLY` | `false` | Keep the raw API tool to GET requests even when writes are on. |
| `FREEAGENT_UPDATE_CHECK` | `true` | Ask github.com, at most once a day, whether a newer release exists, and say so in `freeagent-mcp status` and the `freeagent_get_auth_status` tool. The request carries no credentials and nothing about you or your books, and nothing is installed. The answer is kept in `update-check.json` beside the token file. Development builds and pre-releases never ask. |

### Confirming changes

With writes on, the server shows you each change before it sends it, and waits for you to accept or decline it in your MCP client (an MCP elicitation). The model can't answer for you: the answer comes from the client, it can only be used once, and a call only sends the exact requests you saw, in order. If FreeAgent's data changes between the preview and your answer, so that a request would be different, it isn't sent and the assistant has to ask again.

- The dialog shows the fields a change sets, as `category: 285 → 250` for an update, then the request it sends (such as `PUT /bank_transaction_explanations/123`). Deletions show the record they remove, and emails their recipient, subject and the whole message. Some clients show only the first few lines of the dialog (Claude Code shows three), so the fields come first.
- For writes (not deletions or emails), **Don't ask again for 15 minutes** lets further writes go ahead without a dialog, for working through many transactions at once.
- `FREEAGENT_CONFIRM` sets which kinds of change ask. The kind comes from what the call would send, whichever tool sends it: a deletion (a `DELETE`, or lines marked for deletion) or an email to a customer (sending, scheduling an invoice, or turning on FreeAgent's reminder and thank-you emails); anything else is a write.
- Clients that can't show a dialog can't make the changes that need one: the tool says so, and nothing changes. Over HTTP the client must use MCP version 2026-07-28 or later. To make changes without asking (for example in scripts), set `FREEAGENT_CONFIRM=none`.
- `dry_run: true` previews without asking. The audit log records each answer as `confirmation`: `accepted`, `trusted` (within 15 minutes of accepting), `declined`, `cancelled` or `unavailable`.

## MCP transport

| Variable | Default | Description |
|---|---|---|
| `MCP_TRANSPORT` | `stdio` (`http` in the image) | `stdio` for clients that start the server themselves, or `http` for Streamable HTTP at `/mcp`. |
| `MCP_HTTP_HOST` | `127.0.0.1` (`0.0.0.0` in the image) | Address to listen on. |
| `MCP_HTTP_PORT` | `8080` | Port to listen on. |
| `MCP_AUTH_TOKEN` | **required for http** | Clients must send `Authorization: Bearer <token>`. At least 16 characters; generate one with `openssl rand -hex 32`. |
| `MCP_ALLOWED_HOSTS` | | Comma-separated `host` or `host:port` entries allowed in the `Host` header (and, for browsers, `Origin`), as DNS rebinding protection. |
| `MCP_ALLOW_UNAUTHENTICATED` | `false` | Serve http without a bearer token. Only behind something that authenticates every request, and only with `MCP_ALLOWED_HOSTS`. |

`/health` answers `{"status":"ok"}` without authentication, for health checks.

## Connecting MCP clients

[Installing](install.md) has the quick routes: the bundle for Claude Desktop, and `freeagent-mcp setup` for Claude Code. By hand:

**Claude Code (stdio):**

```sh
claude mcp add freeagent -e FREEAGENT_CLIENT_ID=... -e FREEAGENT_CLIENT_SECRET=... -- /path/to/freeagent-mcp
```

After `freeagent-mcp setup` the two variables can be left out: `claude mcp add freeagent -- /path/to/freeagent-mcp`.

**Claude Code (http):**

```sh
claude mcp add --transport http freeagent http://localhost:8080/mcp --header "Authorization: Bearer <MCP_AUTH_TOKEN>"
```

**Claude Desktop** (`claude_desktop_config.json`, if you'd rather not use the bundle):

```json
{
  "mcpServers": {
    "freeagent": {
      "command": "/path/to/freeagent-mcp",
      "env": {
        "FREEAGENT_CLIENT_ID": "...",
        "FREEAGENT_CLIENT_SECRET": "..."
      }
    }
  }
}
```

**Docker in stdio mode**, for clients that start the server themselves:

```sh
docker run -i --rm -e MCP_TRANSPORT=stdio --env-file .env -v freeagent-data:/data freeagent-mcp
```

## Example configurations

A bookkeeping assistant that can categorise bank transactions and record bills, but not delete or email anything:

```sh
FREEAGENT_ALLOW_WRITES=true
FREEAGENT_TOOLSETS=account,reference,contacts,bills,banking
FREEAGENT_AUDIT_LOG=/audit/freeagent-mcp.jsonl
```

Read-only reporting for an accountant:

```sh
FREEAGENT_TOOLSETS=account,reference,accounting,banking
```
