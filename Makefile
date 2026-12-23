VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
BUF := npx --yes @bufbuild/buf@1.76.0
GOLANGCI := go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0
CODEGEN := go tool -modfile=tools/go.mod oapi-codegen
RUN := docker compose --progress quiet run --rm
CENTRE := docker compose --env-file .env.centre
VENDOR := docker run --rm --interactive --network none --user "$$(id -u):$$(id -g)" --volume "$(CURDIR)/.vendor:/vendor" --workdir /vendor cctv-platform-vendor
OURS := label=com.docker.compose.project
TEST_COMPOSE := docker compose --file test/compose.yaml
HELM := go run helm.sh/helm/v4/cmd/helm@v4.3.3
PROMETHEUS := $(shell sed -n 's|.* image: \(prom/prometheus:.*\)|\1|p' compose.yaml)
PROMTOOL := docker run --rm --network none --entrypoint promtool

PLATE ?=
MATCH ?= similar
REASON ?= demo search from the terminal
CUSTOMER ?= Demo site
CAMERAS ?= 50
UNTIL ?= $(shell date -d '+1 year' +%F)
FEATURES ?= appearance-search,video,exchange
HOURS ?= 6
FILE ?=
AGAINST ?= main

.PHONY: help
help: ## show this list
	@awk -F ':.*## ' '/^[a-z-]+:.*## / { printf "  %-18s %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

.PHONY: secrets image up demo page alerts cameras discover video search audit licence smoke drill status logs ps down destroy
.PHONY: monitoring support support-view support-close backup backups restore backup-drill bundle
.PHONY: centre centre-alerts centre-search centre-sites centre-drill centre-destroy
secrets: ## create .env with random passwords, or add what an update needs
	@deploy/secrets.sh
	@[ ! -e .env.centre ] || ENV_FILE=.env.centre PROJECT=cctv-centre deploy/secrets.sh

# There is no vendor yet, so this machine becomes one. Only the public part of the key goes into the image.
.vendor/licence.pub:
	docker build --target vendor --tag cctv-platform-vendor .
	mkdir -p -m 700 .vendor
	$(VENDOR) licensor new-key

image: secrets .vendor/licence.pub ## build the image and select it in .env
	docker build --build-arg VERSION=$(VERSION) --build-arg VENDOR_KEYS="$$(cat .vendor/licence.pub)" --tag cctv-platform:$(VERSION) .
	@sed -i '/^VERSION=/d' .env && echo 'VERSION=$(VERSION)' >> .env

up: image ## build and start the platform
	@# Compose changes a network only if nobody else is connected to it, and it leaves out the simulator of the demo.
	@deploy/networks.sh || { echo "Everything stops once, to get new networks. The data stays."; $(MAKE) --no-print-directory down; }
	docker compose up --detach --wait --remove-orphans

demo: up ## start the platform with a made-up site and traffic
	@deploy/demo.sh

page: ## say where the operators' page is, and who can sign in there
	@echo "http://$$(sed -n 's/^API_BIND=//p' .env):8480"
	@echo "olena is a supervisor and andrii an operator, and their password is $$(sed -n 's/^DEMO_PASSWORD=//p' .env)"

alerts: ## follow the live alerts
	@$(RUN) opcli alerts

cameras: ## show the cameras and whether they are recorded
	@$(RUN) opcli cameras

discover: ## search the networks of this machine for ONVIF cameras
	@docker run --rm --network host cctv-platform:$$(sed -n 's/^VERSION=//p' .env) cctvctl camera discover

video: ## save the video of the newest alert to alert.mp4
	@$(RUN) --no-TTY opcli video -wait 3m < /dev/null > alert.mp4 || { rm -f alert.mp4; exit 1; }
	@echo "saved alert.mp4"

search: ## search detections: PLATE=AA1234BB MATCH=exact|pattern|similar
	@$(RUN) opcli search -plate '$(PLATE)' -match '$(MATCH)' -reason '$(REASON)'

audit: ## show and verify the audit log
	@$(RUN) opcli audit

licence: ## be the vendor and the site: ask for a licence, sign it, install it (CAMERAS=50 UNTIL=2027-12-31 FEATURES=video)
	docker build --quiet --target vendor --tag cctv-platform-vendor .
	@$(RUN) --no-TTY ctl licence request < /dev/null > .vendor/request.json
	@$(VENDOR) licensor issue -customer '$(CUSTOMER)' -cameras '$(CAMERAS)' -until '$(UNTIL)' -features '$(FEATURES)' \
		< .vendor/request.json > .vendor/licence.txt
	@cat .vendor/licence.txt
	@$(RUN) --no-TTY ctl licence install < .vendor/licence.txt

smoke: ## check the running demo: an alert, a search, a video, the audit log
	@deploy/smoke.sh

drill: ## take the databases of the running demo away one by one and check what still works
	@deploy/drill.sh

centre: ## start a second installation as the centre of the demo, and let the demo join it
	@deploy/centre.sh

centre-alerts: ## follow what the sites report to the centre
	@$(CENTRE) --progress quiet run --rm opcli alerts

centre-search: ## search the sites from the centre: PLATE=AA1234BB MATCH=exact|pattern|similar
	@$(CENTRE) --progress quiet run --rm opcli search -sites -plate '$(PLATE)' -match '$(MATCH)' -reason '$(REASON)'

centre-sites: ## show the sites of the centre and how they are doing
	@$(CENTRE) --progress quiet run --rm opcli sites

centre-drill: ## cut the line between the demo and its centre and check what still works
	@deploy/centre-drill.sh

centre-destroy: ## delete the centre of the demo; the site leaves it
	-@$(RUN) --no-TTY ctl uplink leave < /dev/null
	@$(MAKE) --no-print-directory remove PROJECT=cctv-centre
	rm -f .env.centre

status: ## compare the stream with the search databases, and show the alarms
	@$(RUN) ctl status

monitoring: ## start the dashboard with the metrics and the alarms
	docker compose up --detach --wait grafana
	@echo "http://$$(sed -n 's/^GRAFANA_BIND=//p' .env):8484, the user is admin and the password is GRAFANA_PASSWORD in .env"

support: ## pack what the vendor needs to find a fault, without plates and passwords: HOURS=6
	@HOURS=$(HOURS) deploy/support.sh

support-view: ## be the vendor: show a support package with the dashboard of its site: FILE=support-....tar.gz
	@deploy/support-view.sh '$(FILE)'

support-close: ## remove what support-view has unpacked
	docker compose --file deploy/support-view/compose.yaml down --volumes
	rm -rf .support

backup: ## make an encrypted backup of everything in BACKUP_FOLDER, see .env
	@deploy/backup.sh

backups: ## list the backups
	@$(RUN) --no-TTY restic snapshots --compact

restore: ## put a backup in the place of what is here: SNAPSHOT=feedb18a, without it the newest
	@[ -e .env ] || deploy/env-from-backup.sh
	@$(MAKE) --no-print-directory image
	@deploy/restore.sh

backup-drill: ## lose the whole demo, get it back from its backup and compare
	@deploy/backup-drill.sh

bundle: image ## build the one file that installs the platform on a server without internet
	@deploy/bundle/build.sh $(VERSION)

logs: ## follow the logs of the services
	docker compose logs --follow --tail 50 ingest indexer alerter recorder api centre uplink mediamtx

ps: ## show the state of the containers
	docker compose --profile '*' ps

down: ## stop everything and keep the data
	@if [ -e .env.centre ]; then $(CENTRE) --profile '*' down; fi
	docker compose --profile '*' down

destroy: ## stop everything and delete the data and the passwords
	@$(MAKE) --no-print-directory remove PROJECT=cctv-centre
	@$(MAKE) --no-print-directory remove PROJECT=cctv-platform
	rm -f .env .env.centre

# By label and not with Compose, which would want the .env that may be missing.
.PHONY: remove
remove:
	docker ps --all --quiet --filter $(OURS)=$(PROJECT) | xargs --no-run-if-empty docker rm --force
	docker volume ls --quiet --filter $(OURS)=$(PROJECT) | xargs --no-run-if-empty docker volume rm
	docker network ls --quiet --filter $(OURS)=$(PROJECT) | xargs --no-run-if-empty docker network rm

.PHONY: check lint lint-contracts breaking test test-alarms test-chart test-page test-browser test-integration generate build-page bench
check: lint lint-contracts test test-alarms test-chart test-page ## lint and run the tests that need no databases

lint: ## lint the code
	$(GOLANGCI) run

lint-contracts: ## lint the contracts of the events and the two APIs
	$(BUF) lint
	REDOCLY_TELEMETRY=off npx --yes @redocly/cli@2.98.0 lint api/openapi/ingest.yaml api/openapi/operator.yaml

breaking: ## compare the events with those of another commit: AGAINST=main
	$(BUF) breaking --against '.git#ref=$(AGAINST)'

test: ## run the tests that need no databases
	go test -race ./...

test-alarms: ## check the alarms against made-up metrics
	$(PROMTOOL) --volume "$(CURDIR)/deploy/monitoring:/etc/prometheus:ro" --workdir /etc/prometheus $(PROMETHEUS) check config prometheus.yml
	$(PROMTOOL) --volume "$(CURDIR)/deploy/monitoring:/etc/prometheus:ro" --workdir /etc/prometheus $(PROMETHEUS) test rules rules_test.yml

test-chart: ## check the Helm chart, and that it says the same as compose.yaml
	$(HELM) lint --strict deploy/chart
	HELM="$(HELM)" go test -count 1 -run 'Chart|Secret|Pod' ./deploy

web/node_modules: web/package-lock.json
	npm --prefix web ci
	@touch web/node_modules

test-page: web/node_modules ## check the types and the logic of the operators' page
	cd web && npx tsc --noEmit && npx tsc -p test && npm test

test-browser: web/node_modules ## use the page of the running demo in Chrome, as its operators do
	@cd web && PASSWORD="$$(sed -n 's/^DEMO_PASSWORD=//p' ../.env)" npm run --silent browser

test-integration: ## run all tests against real databases in containers
	$(TEST_COMPOSE) up --detach --wait
	. test/env.sh && go test -race -tags integration ./...; status=$$?; $(TEST_COMPOSE) down --volumes; exit $$status

generate: ## regenerate the code from the contracts
	rm -rf internal/gen/eventsv1 internal/gen/exchangev1
	$(BUF) generate
	$(CODEGEN) -config api/openapi/codegen/ingest.yaml api/openapi/ingest.yaml
	$(CODEGEN) -config api/openapi/codegen/operator.yaml api/openapi/operator.yaml
	npx --yes openapi-typescript@7.13.0 api/openapi/operator.yaml --default-non-nullable=false --output web/src/operator.d.ts
	$(MAKE) --no-print-directory build-page

build-page: web/node_modules ## compile the operators' page into web/static/js, which is part of the api service
	rm -rf web/static/js
	cd web && npx tsc

bench: ## measure the searches on 10 million made-up detections, in databases of their own
	$(TEST_COMPOSE) up --detach --wait
	. test/env.sh && CLICKHOUSE_DATABASE=default go run ./test/bench; status=$$?; $(TEST_COMPOSE) down --volumes; exit $$status
