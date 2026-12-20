GO := go

# go.nhat.io/cpy/v3 asks pkg-config for python-3.12-embed; map it to the
# python3-embed package installed on this machine so Go builds work with any
# CPython version that provides the development headers.
export PKG_CONFIG := $(CURDIR)/scripts/pkg-config-cpy

# swaggo/swag v2, golangci-lint and govulncheck are pinned as Go tools in
# go.mod; invoke them via `go tool`.
#
# CONTAINER is the runtime for the local dependency stack
# (docker-compose/docker-compose.yml): podman is preferred when its
# docker-API socket is active, the docker daemon is the fallback, and the
# variable is empty when neither is usable. Override with `make CONTAINER=...`.
CONTAINER ?= $(shell command -v podman >/dev/null 2>&1 && test -S "$${XDG_RUNTIME_DIR:-/run/user/$$(id -u)}/podman/podman.sock" && echo podman || { command -v docker >/dev/null 2>&1 && docker info >/dev/null 2>&1 && echo docker; })
COMPOSE := $(CONTAINER) compose -f docker-compose/docker-compose.yml
SWAG := $(GO) tool swag
# Search dirs are listed explicitly: with Go packages under api/, controller/,
# model/, config/, auth/, utils/ and cmd/, swag would see duplicate type names when
# starting from the repository root and generate mangled schema names.
SWAG_ARGS := init --v3.1 -g openapi_general.go -d ./api,./controller,./model,./config,./auth,./utils,./cmd,./tests -o ./api/docs --parseDependency
LINT := $(GO) tool golangci-lint
VULN := $(GO) tool govulncheck
GINKGO := $(GO) tool ginkgo

# The release version is statically declared in version/version.go and is the
# single source of truth: `make tag` reads it from there to name the tag, and
# the build stamps it into the binary via -ldflags together with the build
# date. Nothing is derived from git. Override for a one-off build with
# `make build VERSION=...`.
VERSION_FILE := version/version.go
VERSION := $(shell sed -n 's/^[[:space:]]*var[[:space:]]*Version = "\([^"]*\)".*/\1/p' $(VERSION_FILE) | head -n 1)
DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -X github.com/kakwa/strangsible/version.Version=$(VERSION) \
	-X github.com/kakwa/strangsible/version.Date=$(DATE)

.PHONY: all build run tag test coverage ui-coverage tidy vet lint vulncheck fmt ui ui-dev swag swag-check generate start-deps stop-deps docs-api-assets public-doc serve-md-doc

all: build

# Build the UI into ui/dist first: the output is embedded into the server
# binary at compile time (see ui/ui.go), so a stale or missing dist would
# end up baked into bin/strangsible-server. The version and build date are
# stamped in via -ldflags (see above); `strangsible-server version` prints
# them.
build: swag ui
	$(GO) build -ldflags "$(LDFLAGS)" -o bin/strangsible-server ./cmd/strangsible-server

run: build
	./bin/strangsible-server serve

# Cut a release: `make tag` reads the version statically declared in
# version/version.go, verifies that CHANGELOG.md has an entry for it, that
# the working tree has no uncommitted changes and that the tag does not
# exist yet, then creates an annotated tag at HEAD and pushes it. The push
# triggers the docs workflow, which publishes the versioned docs for the tag.
tag:
	@test -n "$(VERSION)" || { echo "could not read the version from $(VERSION_FILE)" >&2; exit 1; }
	@grep -q "^## \[$(VERSION)\]" CHANGELOG.md || { echo "CHANGELOG.md has no ## [$(VERSION)] entry; add one before tagging" >&2; exit 1; }
	@test -z "$$(git status --porcelain --untracked-files=no)" || { echo "working tree has uncommitted changes; commit or stash them first" >&2; exit 1; }
	@git rev-parse -q --verify "refs/tags/$(VERSION)" >/dev/null 2>&1 && { echo "tag $(VERSION) already exists" >&2; exit 1; } || true
	git tag -a "$(VERSION)" -m "strangsible $(VERSION)"
	git push origin "$(VERSION)"
	@echo "pushed $(VERSION); the docs workflow will publish the versioned docs"

# The integration suites run against a live PostgreSQL and Vault. When the
# STRANGSIBLE_TEST_* variables are not provided (e.g. locally), scripts/run-with-deps.sh
# brings up what is missing (podman or docker), exports the variables, and
# tears the stack down again; with the variables set (CI) it runs as-is.
test: swag
	sh scripts/run-with-deps.sh "$(CONTAINER)" $(GINKGO) -r --keep-going

# Like test, but with coverage: -coverpkg=./... makes every test binary
# instrument the whole module (without it the integration suites, which have
# no statements of their own, would contribute nothing to the coverage of
# api, store, ...), and -r walks the whole module so the tests/integration
# suites join the run (and the merged profile) alongside the unit suites.
# The UI e2e coverage report follows.
coverage: swag
	sh scripts/run-with-deps.sh "$(CONTAINER)" $(GINKGO) -r --keep-going --cover --coverpkg=./... --coverprofile=coverage.out --output-dir=.
	$(GO) tool cover -func=coverage.out | tail -1
	$(GO) tool cover -html=coverage.out -o coverage.html
	$(MAKE) ui-coverage

# UI coverage: build an instrumented bundle (separately from dist/, so a
# normal UI build is left untouched), exercise it with the Cypress e2e suite,
# then write the NYC report to ui/coverage (text summary + HTML + LCOV).
ui-coverage:
	rm -rf ui/.nyc_output ui/coverage ui/dist-coverage
	cd ui && npm install
	cd ui && VITE_COVERAGE=true npm run build -- --outDir dist-coverage
	cd ui && VITE_COVERAGE=true MOCK_DIST=dist-coverage npm run test:e2e

vet: swag
	$(GO) vet ./...

# Lint the whole module with golangci-lint (pinned in go.mod) and check the
# UI/docs formatting with Prettier — the read-only counterpart of make fmt.
lint: swag
	$(LINT) run ./...
	cd ui && npm install && npm run format:check

# Scan direct and indirect dependencies for known vulnerabilities
# (golang.org/x/vuln, pinned in go.mod). Needs network access to the
# vulnerability database.
vulncheck:
	$(VULN) ./...

tidy:
	$(GO) mod tidy

# Format Go code and the UI (including Markdown files) with Prettier.
fmt:
	$(GO) fmt ./...
	cd ui && npm install && npm run format

# Regenerate the checked-in OpenAPI 3.1 document from swag annotations.
swag:
	$(SWAG) $(SWAG_ARGS)

generate: swag

swag-check:
	$(MAKE) swag
	git diff --exit-code -- api/docs/docs.go api/docs/swagger.json api/docs/swagger.yaml

# Bring up the local integration stack (Vault, PostgreSQL, LDAP, Keycloak,
# four SSH nodes) with the detected container runtime (podman preferred,
# see CONTAINER) and print the Vault AppRole credentials. The Vault health
# check only passes after the init script has finished, so the credentials
# are ready when this returns. See docker-compose/README.md.
start-deps:
	@test -n "$(CONTAINER)" || { echo "no container runtime (podman or docker) found" >&2; exit 1; }
	$(COMPOSE) up -d --wait
	@echo "Vault AppRole (project strangsible):"
	@$(CONTAINER) exec -e VAULT_ADDR=http://127.0.0.1:8200 -e VAULT_TOKEN=root \
		strangsible-vault vault read -field=role_id auth/approle/role/strangsible/role-id \
		| sed 's/^/  role_id: /'
	@$(CONTAINER) exec -e VAULT_ADDR=http://127.0.0.1:8200 -e VAULT_TOKEN=root \
		strangsible-vault vault write -field=secret_id -f auth/approle/role/strangsible/secret-id \
		| sed 's/^/  secret_id: /'

stop-deps:
	@test -n "$(CONTAINER)" || { echo "no container runtime (podman or docker) found" >&2; exit 1; }
	$(COMPOSE) down

# Build the UI into ui/dist (served by the strangsible server).
ui:
	cd ui && npm install && npm run build

ui-dev:
	cd ui && npm run dev

# Build the public documentation site (Docusaurus) into docs/website/build.
# Versioned docs are managed by `cd docs/website && npm run version -- <tag>`
# (run by the docs workflow on tag publish) and committed under docs/website/versioned_*.
# Publish the generated OpenAPI document and the Stoplight Elements assets
# used by the iframe in docs/207-reference-api.md.
docs-api-assets: swag
	mkdir -p docs/website/static/api
	cp api/docs/swagger.json docs/website/static/api/openapi.json
	cd docs/website && npm install
	cp docs/website/node_modules/@stoplight/elements/styles.min.css docs/website/static/api/styles.min.css
	cp docs/website/node_modules/@stoplight/elements/web-components.min.js docs/website/static/api/web-components.min.js

# Build the documentation site into docs/website/build.
public-doc: docs-api-assets
	cd docs/website && npm run build

# Live-reloading Docusaurus dev server for the docs (watches docs/ markdown).
serve-md-doc: docs-api-assets
	cd docs/website && npm run start -- --no-open
