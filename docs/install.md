# Installing

The [README](../README.md) covers the two quickest routes: the bundle for Claude Desktop, and Homebrew with `freeagent-mcp setup` for Claude Code. This page has the rest.

## Your FreeAgent app

Every route needs an app of your own in FreeAgent. FreeAgent has no shared sign-in for tools like this one, and an app's secret can't be kept secret inside a program anyone can download, so freeagent-mcp doesn't ship one.

1. Sign in to the [FreeAgent Developer Dashboard](https://dev.freeagent.com) and create an app. The name is what you'll see on the page where you click **Approve**.
2. Add `http://localhost:8976/callback` to its OAuth redirect URIs.
3. Copy its **OAuth identifier** and **OAuth secret**.

The app does nothing by itself. It only gains access when a FreeAgent user logs in and approves it, and then it has that user's access: FreeAgent's OAuth has no scopes. [Security](security.md) explains how to limit that with a lower permission level.

## Claude Desktop

Download [freeagent-mcp.mcpb](https://github.com/tomkp/freeagent-mcp/releases/latest/download/freeagent-mcp.mcpb) and open it, or drag it into **Settings → Extensions**. Choose **Install**, paste the identifier and secret when Claude asks for them (the secret is kept in your system's keychain), and switch the extension on if it is still shown as disabled. The one file works on macOS (Apple silicon and Intel) and Windows.

Then start a new chat and ask Claude to log in to FreeAgent. It gives you a link; open it, log in and click **Approve**. The browser is sent back to this computer, where the server is listening, and the login is saved in `~/.config/freeagent-mcp/tokens.json`, so you only do this once.

If Claude says it can't see your FreeAgent data, or suggests a different connector, the extension is switched off. Open **Settings → Extensions**, switch FreeAgent on and start a new chat.

The extension's settings also hold the switches for [changes](../README.md#turning-on-changes), deleting and emailing customers, all off to begin with. With changes on, the server asks you to accept each one in a dialog before it is sent. If Claude reports that it can't ask you, that client can't show the dialog, and nothing is changed; [Confirming changes](configuration.md#confirming-changes) explains the choices.

## Homebrew

```sh
brew install tomkp/tap/freeagent-mcp
freeagent-mcp setup
```

`setup` asks for the app's identifier and secret, prints the link to log in with, and waits for you to click **Approve**. Only once the login has worked does it save the two, in `~/.config/freeagent-mcp/app.json`, readable only by you. Then it offers to add the server to Claude Code. For other clients it prints the line to add to their settings.

Run it again at any time: it leaves a working login alone.

## Without Homebrew

Download the archive for your platform from the [latest release](https://github.com/tomkp/freeagent-mcp/releases/latest) and unpack it, or install it with Go 1.26+:

```sh
go install github.com/tomkp/freeagent-mcp/cmd/freeagent-mcp@latest
```

Then run `./freeagent-mcp setup` (or `freeagent-mcp setup` after `go install`). On macOS a downloaded binary is quarantined because it isn't signed: clear that first with `xattr -d com.apple.quarantine ./freeagent-mcp`. To build from a clone instead, run `make build`, which writes `bin/freeagent-mcp`.

## By hand

Everything `setup` does can be done yourself, with the identifier and secret in the environment instead of a file:

```sh
export FREEAGENT_CLIENT_ID=... FREEAGENT_CLIENT_SECRET=...
freeagent-mcp login     # open the URL it prints, log in and click Approve
freeagent-mcp status    # check it worked
claude mcp add freeagent \
  -e FREEAGENT_CLIENT_ID=... -e FREEAGENT_CLIENT_SECRET=... \
  -- /path/to/freeagent-mcp
```

The environment wins over `app.json`, so a client given these variables ignores a saved app.

## The sandbox

To try it without touching your real books, use FreeAgent's sandbox. Sign up for a sandbox company at [signup.sandbox.freeagent.com](https://signup.sandbox.freeagent.com/signup) and finish its setup steps, create an app for the sandbox in the Developer Dashboard, and set `FREEAGENT_SANDBOX=true` (in Claude Desktop, switch on **Use the FreeAgent sandbox**):

```sh
FREEAGENT_SANDBOX=true freeagent-mcp setup
```

The sandbox keeps its own app and login (`app-sandbox.json` and `tokens-sandbox.json`), so it never mixes with production, and `setup` registers the server with `FREEAGENT_SANDBOX=true`.

## With Docker

Each release publishes an image for amd64 and arm64 at `ghcr.io/tomkp/freeagent-mcp`. It serves Streamable HTTP on port 8080 and needs a bearer token of your choosing. With Compose, from a clone, which keeps the settings in a file and locks the container down further:

```sh
cp example.env .env
# Edit .env: FREEAGENT_CLIENT_ID, FREEAGENT_CLIENT_SECRET, and a random MCP_AUTH_TOKEN (openssl rand -hex 32)
docker compose run --rm -p 127.0.0.1:8976:8976 freeagent-mcp login
docker compose up -d
```

Then connect:

```sh
claude mcp add --transport http freeagent http://<docker-host>:8080/mcp \
  --header "Authorization: Bearer <MCP_AUTH_TOKEN>"
```

If your browser isn't on the Docker host, the page after **Approve** won't load. That's fine: copy the URL from the address bar and paste it into the terminal. You can also log in from the assistant with `freeagent_start_auth`: your MCP client shows you the link, and the server catches the redirect after you click **Approve** (or the assistant passes the address you paste to `freeagent_complete_auth`).

To use the published image without a clone:

```sh
docker volume create freeagent-data
docker run --rm -it -p 127.0.0.1:8976:8976 -v freeagent-data:/data \
  -e FREEAGENT_CLIENT_ID=... -e FREEAGENT_CLIENT_SECRET=... \
  ghcr.io/tomkp/freeagent-mcp:latest login
docker run -d --name freeagent-mcp -p 127.0.0.1:8080:8080 -v freeagent-data:/data \
  -e FREEAGENT_CLIENT_ID=... -e FREEAGENT_CLIENT_SECRET=... -e MCP_AUTH_TOKEN=$(openssl rand -hex 32) \
  ghcr.io/tomkp/freeagent-mcp:latest
```

## Updating

Nothing updates itself. The server checks once a day whether a newer release exists, and `freeagent-mcp status` and the login status the assistant can ask for then say so. ([Configuration](configuration.md) has the setting that turns the check off.)

| Installed with | To update |
|---|---|
| Claude Desktop | Download [freeagent-mcp.mcpb](https://github.com/tomkp/freeagent-mcp/releases/latest/download/freeagent-mcp.mcpb) again, open it and install it as you did the first time. |
| Homebrew | `brew upgrade freeagent-mcp` |
| A downloaded binary | Download the new archive from the [latest release](https://github.com/tomkp/freeagent-mcp/releases/latest) and replace the old binary. |
| `go install` | Run the same `go install ...@latest` command again. |
| Docker | `docker pull ghcr.io/tomkp/freeagent-mcp:latest` and start the container again, or, from a clone, `git pull` and `docker compose up -d --build`. |

Your login and the saved app are kept in `~/.config/freeagent-mcp` (the `freeagent-data` volume with Docker), which an update doesn't touch. The [changelog](../CHANGELOG.md) says what changed, with anything that needs action marked **Breaking:**.

## Settings

The most useful ones; [Configuration](configuration.md) has them all.

```sh
FREEAGENT_ALLOW_WRITES=true                          # let the assistant create and update records
FREEAGENT_TOOLSETS=account,reference,banking,bills   # optional: expose fewer tools
FREEAGENT_FILES_DIR=~/receipts                       # optional: the one folder it may read receipts from and save downloads to
FREEAGENT_AUDIT_LOG=stderr                           # optional: log every change
```
