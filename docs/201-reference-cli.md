---
id: reference-cli
title: 'Command line'
---

# Command line

## Help

```sh
strangsible-server help
strangsible-server [command] --help
```

## Starting Strangsible Server

```sh
strangsible-server serve -s path/to/server.yml -p path/to/project.yml
```

# Managing local users

Create:

```sh
strangsible-server user -s path/to/server.yml add <USER_NAME> --role <ROLE> [--password-stdin]
```

Update:

```sh
strangsible-server user update <USER_NAME> --role <ROLE> [--password-stdin]
```

List:

```sh
strangsible-server user list
```

Remove:

```sh
strangsible-server user remove <USER_NAME>
```

## Workers

> **Warning:** the `worker` subcommand is started by the master process,
> not for direct use. Run it only as an internal child of `serve`.

```sh
strangsible-server worker --socket ... --worker-id ... [-s server.yml -p project.yml ...]
```

## Shell completion

```sh
strangsible-server completion bash|zsh|fish|powershell > completion-script
```

# Client CLI (`strangsible-client`)

The `strangsible-client` binary is the client CLI for authenticating against a
Strangsible server and managing project secrets.

## Global flags and environment variables

| Flag               | Environment variable   | Description                                 |
| ------------------ | ---------------------- | ------------------------------------------- |
| `-u`, `--url`      | `STRANGSIBLE_URL`      | Strangsible server base URL.                |
| `-t`, `--token`    | `STRANGSIBLE_TOKEN`    | API bearer token.                           |
| `-p`, `--project`  | `STRANGSIBLE_PROJECT`  | Project name for secret commands.           |
| `-k`, `--insecure` | `STRANGSIBLE_INSECURE` | Skip TLS certificate verification (opt-in). |

## Browser login (`strangsible-client login`)

Opens the server's `/cli-login` page in a browser, waits for the loopback
callback, and prints `export STRANGSIBLE_URL=...` and
`export STRANGSIBLE_TOKEN=...` to stdout (suitable for `eval`):

```sh
eval "$(strangsible-client login --url https://strangsible.example.com)"
```

Flags:

- `--ttl-hours <N>` — token lifetime in hours (default: `12`).
- `--name <NAME>` — token name (default: `cli-<timestamp>`).
- `--no-browser` — print the login URL to stderr instead of opening a browser.
- `--raw` — print only the raw token to stdout.
- `--timeout <DURATION>` — maximum wait time for the browser callback (default: `5m`).

## Managing secrets (`strangsible-client secrets`)

All `secrets` subcommands require `--url` (or `STRANGSIBLE_URL`), `--project`
(or `STRANGSIBLE_PROJECT`), and a token with the `secret-manager` or `admin`
role (`--token` or `STRANGSIBLE_TOKEN`).

```sh
# List secrets in the project (--json for JSON output)
strangsible-client secrets list

# Read a secret's current value (--all for all versions, --json for full object)
strangsible-client secrets get <NAME>

# Create, rotate/update, upsert, or delete a secret
strangsible-client secrets create <NAME> [VALUE] [--value V ...] [--settings JSON]
strangsible-client secrets update <NAME> [VALUE] [--value V ...] [--settings JSON]
strangsible-client secrets set    <NAME> [VALUE] [--value V ...] [--settings JSON]
strangsible-client secrets delete <NAME>

# Batch import from a strangsible_secret local YAML file
# (defaults to STRANGSIBLE_LOCAL_FILE or ./strangsible-secrets.yml)
strangsible-client secrets import [FILE] [--update] [--dry-run]

# Export project secrets to a local YAML file (mode 0600) or stdout (-)
strangsible-client secrets export [FILE]
```

If `[VALUE]` and `--value` are omitted on `create`, `update`, or `set`, the
value is read from stdin.

## Version and shell completion

```sh
strangsible-client version
strangsible-client completion bash|zsh|fish|powershell > completion-script
```
