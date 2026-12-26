.PHONY: generate console console-dev console-test build test test-pg run dev mailbox pg-up pg-down lint-js lint-js-fix site

generate:
	go generate ./...

# The web console: a React app in internal/console/ui, built into internal/console/web, which the
# binary embeds. Needs Node. The output is not in git, so run this before `go build`.
UI = internal/console/ui

internal/console/ui/node_modules: $(UI)/package-lock.json
	npm ci --prefix $(UI) --no-audit --no-fund
	@touch $@

console: $(UI)/node_modules
	npm run build --prefix $(UI)

# The console on :5173 with hot reload, talking to `make dev` on $(ADDR).
console-dev: $(UI)/node_modules
	npm run dev --prefix $(UI)

console-test: $(UI)/node_modules
	npm run typecheck --prefix $(UI)
	npm test --prefix $(UI)

# One self-contained binary: the console, the API, the OpenAPI document and the migrations are embedded.
build: console
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o bin/marquire ./cmd/marquire

OXLINT = tools/lint/node_modules/.bin/oxlint
JS = internal/console/ui/src sdk/typescript/src sdk/typescript/test scripts

$(OXLINT): tools/lint/package-lock.json
	npm ci --prefix tools/lint --no-audit --no-fund
	@touch $@

# JavaScript and TypeScript. Needs Node. lint-js-fix also adds the blank lines it asks for.
lint-js: $(OXLINT)
	$(OXLINT) --deny-warnings $(JS)

lint-js-fix: $(OXLINT)
	$(OXLINT) --fix $(JS)

tools/site/node_modules: tools/site/package-lock.json
	npm ci --prefix tools/site --no-audit --no-fund
	@touch $@

# The landing page's stylesheet, which is in git. Needs Node. Run it after changing docs/index.html.
site: tools/site/node_modules
	tools/site/node_modules/.bin/tailwindcss -c tools/site/tailwind.config.cjs -i tools/site/input.css -o docs/assets/site.css --minify

test:
	go test -race ./...

# Runs the store contract tests against PostgreSQL. Start it with `make pg-up` first.
test-pg:
	MARQUIRE_TEST_PG_URL="$$(./scripts/pg-url.sh)" go test ./internal/store/...
	MARQUIRE_TEST_APP_PG_URL="$$(./scripts/pg-url.sh)" go test ./internal/app

run: build
	./bin/marquire serve

# Local development: a fixed address. mq-db comes from PATH; to use another build, set
# MARQUIRE_MQDB_BIN or pass MQDB=path/to/mq-db.
MQDB ?= $(MARQUIRE_MQDB_BIN)
ADDR ?= 127.0.0.1:8080

dev: build
	MARQUIRE_MQDB_BIN=$(MQDB) ./bin/marquire serve --addr $(ADDR)

# The newest mails the file mailer wrote (the sign-up confirmation token is in the last one).
mailbox: build
	./bin/marquire mailbox

pg-up:
	docker compose up -d --wait postgres

pg-down:
	docker compose down
