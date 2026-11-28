# Logins for the CLI agents

Tenor can run Claude Code and Codex as the engine behind any role (an LLM profile
of format "Claude Code (CLI agent)" or "Codex (CLI agent)"). Inside the container
each CLI needs a way to authenticate. There are two.

## A login kept in this directory (uses your subscription)

`docker-compose.yml` mounts `cli-login/claude` and `cli-login/codex` into the
container. Log in to each once, from the project directory on the host:

```sh
CODEX_HOME="$PWD/cli-login/codex" codex login
CLAUDE_CONFIG_DIR="$PWD/cli-login/claude" claude    # then type /login
```

These are separate logins from the ones in your home directory, so the CLIs you
use yourself are not affected when a login here is refreshed or removed.

To reuse your own logins instead, set in `.env`:

```sh
TENOR_CODEX_LOGIN_DIR=/home/you/.codex
TENOR_CLAUDE_LOGIN_DIR=/home/you/.claude
```

That gives the CLI inside the container your whole CLI state: history, settings
and anything else kept there.

The CLI process runs as the user who owns the mounted directory, so it can read
the login and write refreshed tokens back. No other agent process can read it.

## An API key (billed to the key)

Put the key in the profile's API Key field. Nothing needs to be mounted.

For Claude Code the field also accepts a subscription token made with
`claude setup-token` (it starts with `sk-ant-oat`): the run then uses your
subscription without a mounted login.

Everything in this directory except this file is ignored by git.
