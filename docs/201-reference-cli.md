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
