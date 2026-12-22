VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
BUF := npx --yes @bufbuild/buf@1.76.0
CODEGEN := go tool -modfile=tools/go.mod oapi-codegen
RUN := docker compose --progress quiet run --rm
TEST_COMPOSE := docker compose --file test/compose.yaml

PLATE ?=
MATCH ?= similar
REASON ?= demo search from the terminal

.PHONY: help
help: ## show this list
	@awk -F ':.*## ' '/^[a-z-]+:.*## / { printf "  %-18s %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

.PHONY: secrets image up demo alerts search audit logs ps down destroy
secrets: ## create .env with random passwords, once
	@deploy/secrets.sh

image: secrets ## build the image and select it in .env
	docker build --build-arg VERSION=$(VERSION) --tag cctv-platform:$(VERSION) .
	@sed -i '/^VERSION=/d' .env && echo 'VERSION=$(VERSION)' >> .env

up: image ## build and start the platform
	docker compose up --detach --wait

demo: up ## start the platform with a made-up site and traffic
	@deploy/demo.sh

alerts: ## follow the live alerts
	@$(RUN) opcli alerts

search: ## search detections: PLATE=AA1234BB MATCH=exact|pattern|similar
	@$(RUN) opcli search -plate '$(PLATE)' -match '$(MATCH)' -reason '$(REASON)'

audit: ## show and verify the audit log
	@$(RUN) opcli audit

logs: ## follow the logs of the services
	docker compose logs --follow --tail 50 ingest indexer alerter api

ps: ## show the state of the containers
	docker compose --profile demo ps

down: ## stop everything and keep the data
	docker compose --profile demo down

destroy: ## stop everything and delete the data and the passwords
	docker compose --profile demo down --volumes
	rm -f .env

.PHONY: check test test-integration generate lint bench
check: lint test ## lint and run the tests that need no databases

lint: ## vet, golangci-lint and the contracts
	go vet -tags integration ./...
	golangci-lint run --build-tags integration
	$(BUF) lint

test: ## run the tests that need no databases
	go test -race ./...

test-integration: ## run all tests against real databases in containers
	$(TEST_COMPOSE) up --detach --wait
	. test/env.sh && go test -race -tags integration ./...; status=$$?; $(TEST_COMPOSE) down --volumes; exit $$status

generate: ## regenerate the code from the contracts
	$(BUF) generate
	$(CODEGEN) -config api/openapi/codegen/ingest.yaml api/openapi/ingest.yaml
	$(CODEGEN) -config api/openapi/codegen/operator.yaml api/openapi/operator.yaml

bench: ## measure the searches on 10 million made-up detections, in databases of their own
	$(TEST_COMPOSE) up --detach --wait
	. test/env.sh && CLICKHOUSE_DATABASE=default go run ./test/bench; status=$$?; $(TEST_COMPOSE) down --volumes; exit $$status
