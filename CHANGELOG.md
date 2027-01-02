## [0.3.1] - 2027-01-02

### Changed

- Refine the favicon/logo artwork for better clarity.

## [0.3.0] - 2027-01-02

### Changed

- Tidy up the web UI, improving layout and consistency across the dashboard, hosts, playbooks, run details, SSH keys, secrets, webhooks and API token pages.
- Add link to public documentation.
- Round favicon for documentation (helps differentiate from a Strangsible deployment).

## [0.2.0] - 2027-01-01

### Added

- Add a manual git sync action in the web UI so a project checkout can be refreshed on demand.
- Expose project git configuration and last sync information through the API.

### Changed

- Replace the pooled worker processes with a short-lived worker spawned for each playbook run, simplifying worker lifecycle management and cleanup.

## [0.1.1] - 2027-01-01

### Added

- Add follow mode to the run detail view, automatically scrolling and refreshing the live task output as a run progresses.
- Expose additional `ansible-playbook` command-line options through server and project configuration.
- Add configuration options for status polling timeouts and forking limits.

### Changed

- Fix status handling and timeouts during run status updates.

### Fixed

- Improve documentation with a demo link and updated reference for server and project configuration files.

## [0.1.0]

### Added

- Initial release of Strangsible, a self-hosted server for running Ansible playbooks across managed hosts with a web UI, REST API and CLI (licensed under GPLv3).
- **Web UI**: Dark mode, bookmarkable routes, per-project tables, run detail views with live SSE task streaming, diffs and error rendering, host filtering by name and group, infinite-scroll pagination, API reference screen and notification tray.
- **Authentication & Authorization**: Local users, OAuth2, OIDC and LDAP with configurable identity-to-role resolution, per-project role management and membership scoping.
- **API, CLI & Tokens**: Versioned REST API with generated OpenAPI documentation and problem details error reporting, CLI subcommands (including `serve`), self-service API tokens and separate webhook keys.
- **Secrets Management**: Versioned secrets, generators, rotation, usage tracking, output scrubbing/anonymization, templating-based exposure to playbooks, per-project machine tokens for workers, and the `strangsible_secret` lookup plugin.
- **Playbook Execution & Scheduling**: High-availability multi-node job management backed by River, per-job intervals and cron schedules with randomized jitter, concurrent-run prevention, on-demand and check-mode runs, run cancellation, environment variable configuration (`.strangsible.yml` / `project.yaml`), and Landlock sandboxing for checkouts and runs.
- **SSH & Git Sync**: Dynamic host and private keys with on-demand host key generation, global well-known host keys and SSH host key CAs, ephemeral SSH user certificate providers, and non-blocking git/git+ssh project synchronization (startup, periodic, webhook and recursive submodules).
- **Facts & History**: Ansible fact collection with foldable views and cross-host `external_fact` injection, per-run task history, configurable run retention/purging and stale host cleanup.
- **Storage & Operations**: SQLite and PostgreSQL backends, supervised worker processes with auto-restart and health/reloading endpoints, build and schema version tracking.
- **Documentation & Testing**: Full documentation site with development instructions and a Go Playground-based validator, docker compose test stack, deterministic seed generator and Cypress end-to-end test suite.
