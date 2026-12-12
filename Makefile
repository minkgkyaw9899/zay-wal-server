COMPOSE ?= podman compose -f deploy/compose.yaml --env-file .env --profile tools

.PHONY: up-lan tls-dev-lan up down logs ps run migrate-up migrate-down migrate-status migrate-reset seed mail-code tls-dev build vet fmt fmt-check test test-integration vuln ci

up: ## start the dev stack in the background (api, postgres, valkey, mailpit)
	$(COMPOSE) up -d --build

down: ## stop the dev stack (keeps volumes)
	$(COMPOSE) down

logs: ## follow api logs
	$(COMPOSE) logs -f api

ps:
	$(COMPOSE) ps

run: ## start the stack with the api in the foreground
	$(COMPOSE) up --build api

migrate-up: ## apply all migrations (migration DB user)
	$(COMPOSE) run --rm migrate up

migrate-down: ## roll back one migration
	$(COMPOSE) run --rm migrate down

migrate-status:
	$(COMPOSE) run --rm migrate status

migrate-reset: ## roll back ALL migrations (dev only, proves Down works)
	$(COMPOSE) run --rm migrate reset-down

seed: ## insert fake dev users and spaces (local only, idempotent, see docs/run-guide.md section 7)
	$(COMPOSE) run --rm seed

mail-code: export EMAIL := $(EMAIL)
mail-code: ## newest OTP for an address from Mailpit: make mail-code EMAIL=demo@example.com
	@./scripts/mail-code.sh "$$EMAIL"

tls-dev: ## create a local CA and server certificate in .local/tls (dev only)
	./scripts/dev-tls.sh

tls-dev-lan: ## reissue ONLY the server certificate with extra names for a phone (TLS_EXTRA_SANS=Mins-MacBook-Air.local), CA unchanged
	./scripts/dev-tls-lan.sh

# Opt-in: publish the dev API on the LAN. LAN_IP=192.168.x.x binds one interface, default is all (0.0.0.0).
up-lan: ## start the stack with the API reachable from the Wi-Fi (dev only, see docs/run-guide.md section 6)
	@case "$(LAN_IP)" in ""|*[!0-9.]*) [ -z "$(LAN_IP)" ] || { echo "LAN_IP must be an IPv4 address"; exit 1; } ;; esac
	@echo "WARNING: seeded dev accounts (demo@example.com and friends, known password) are loginable by everyone on this Wi-Fi if you ran make seed. Re-run seed only on a trusted network."; echo "WARNING: the dev API is now visible to everyone on this Wi-Fi ($(or $(LAN_IP),0.0.0.0):8443). Use a network you trust. Run 'make down && make up' to go back to localhost only."
	API_BIND=$(or $(LAN_IP),0.0.0.0) $(COMPOSE) up -d --build --force-recreate api

build:
	go build ./...

vet:
	go vet ./...

fmt:
	gofmt -w .

fmt-check:
	@test -z "$$(gofmt -l .)" || (gofmt -l . && exit 1)

test:
	go test ./...

test-integration: ## real Postgres and Valkey, runs inside the api container
	$(COMPOSE) exec api go test -tags integration ./...

vuln: ## govulncheck (install: go install golang.org/x/vuln/cmd/govulncheck@latest)
	@command -v govulncheck >/dev/null 2>&1 || { echo "govulncheck not installed"; exit 1; }
	govulncheck ./...

ci: build vet fmt-check test vuln

.PHONY: env
env: ## create .env with random secrets (never overwrites)
	./scripts/init-env.sh
