## [Unreleased]

## [0.1.0]

### Added
- Add Strangsible, a self-hosted server for running Ansible playbooks across managed hosts with a web UI, REST API and CLI.
- Add web UI with dark mode, bookmarkable routes, per-project tables, run detail views, diffs and error rendering, host filtering by name and group, pagination with infinite scroll, an API reference screen and a notification tray.
- Add authentication with local users, OAuth2, OIDC and LDAP, plus configurable identity-to-role resolution and handling of all auth methods from the login page.
- Add per-project role management and project membership scoping to restrict what each user can see and run.
- Add self-service API token management.
- Add secrets and vault integration with versioned secrets, generators, rotation and usage tracking, including an anonymizer/scrubber for secret values.
- Add SSH support for host keys and private keys, git+ssh project synchronization, and ephemeral SSH user certificate providers.
- Add periodic git synchronization: projects with `git.sync_interval` pull their repository on that interval, in addition to the startup sync and hook endpoint.
- Add optional git submodule synchronization (`git.submodules_sync`): on every sync the repository's submodules are initialized and updated to the recorded revisions, recursing into nested submodules.
- Add Landlock sandboxing to isolate project runs, enabled by default.
- Add scheduling with per-job intervals and cron schedules, on-demand runs, check-mode runs and cancellation of running playbooks.
- Add collection of Ansible facts from playbook recaps, including foldable fact views and cross-host facts injected as `external_fact`.
- Add per-run task history and run history retention with configurable purge delays, plus automatic cleanup of stale hosts.
- Add support for both SQLite and PostgreSQL stores, backed by a River job queue with SQLite and Postgres drivers.
- Add generated and served OpenAPI documentation with versioned API routes and flat aliases.
- Add CLI subcommands per flag group, including `serve` to launch the server and versioned API subcommands.
- Add worker process supervision with auto-restart, health pings and a workers status endpoint.
- Add docker compose test stack, deterministic seed dataset generator and a hermetic Cypress end-to-end test suite.
- Add documentation site covering server setup, authentication, SSH, secrets, playbooks and troubleshooting.
- Set license to GPLv3.
- Add build version reporting and schema version tracking: `strangsible-server version` prints the version and build date stamped into the binary at link time, the server records the schema version it runs in the new `versions` table, and `make tag` cuts and pushes a release tag named after the version declared in `version/version.go`.

### Changed
- Start the HTTP(S) listener without waiting for the initial git project sync: syncs now run in the background while the server serves, and the database rows, applier and SSH managers pick up the fresh checkouts when the sync finishes.
- `GET /api/v1/health` answers `{"status":"reloading"}` while the initial project sync is in flight, and the web UI shows a reloading state instead of the empty hosts/playbooks lists until the sync completes and the data is re-fetched.
