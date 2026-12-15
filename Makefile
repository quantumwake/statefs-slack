# statefs-slack: build, test, coverage, lint, end to end, licenses.
.PHONY: build test cover lint lint-gateway e2e e2e-gateway license-check fmt vuln

build:
	go build -o bin/statefs-slack ./cmd/statefs-slack

fmt:
	@out=$$(gofmt -l .); [ -z "$$out" ] || { echo "gofmt needed:"; echo "$$out"; exit 1; }

# go test also runs internal/archtest: the hexagonal boundaries. The
# Postgres adapter's tests need a Postgres: they start one with docker, or
# use the server in STATEFS_SLACK_TEST_PG, or skip with a message.
test:
	go test -race ./...

# The coverage gate (SPEC §9): 95% of statements in internal/. coretest
# is test support (the port contracts), not product code, so it is left out.
cover:
	go test -race -coverprofile=coverage.out $$(go list ./internal/... | grep -v /coretest)
	@go tool cover -func=coverage.out | awk '/^total:/ { sub("%","",$$3); print "coverage " $$3 "%"; if ($$3 < 95) { print "below 95%"; exit 1 } }'

# statefs.directory and links are required chart values; these are
# placeholders for the renders only. The renders cover the enroll Job on
# and off, two links, the NetworkPolicy off, the ServiceMonitor on, a
# metrics scrape peer, and the two refusals (no links, no directory).
CHART_SET = --set statefs.directory=https://directory.example.com --set 'links[0].conversation=statefs' --set 'links[0].channel=C0123456789' --set statefs.username=slack-gateway

lint:
	go vet ./...
	helm lint deploy/chart $(CHART_SET)
	helm template ss deploy/chart $(CHART_SET) >/dev/null
	helm template ss deploy/chart $(CHART_SET) --set enroll.enabled=false >/dev/null
	helm template ss deploy/chart $(CHART_SET) --set 'links[1].conversation=general' --set 'links[1].channel=C0987654321' >/dev/null
	helm template ss deploy/chart $(CHART_SET) --set networkPolicy.enabled=false >/dev/null
	helm template ss deploy/chart $(CHART_SET) --set serviceMonitor.enabled=true >/dev/null
	helm template ss deploy/chart $(CHART_SET) --set networkPolicy.scrape.enabled=true >/dev/null
	@if helm template ss deploy/chart --set statefs.directory=https://d.example >/dev/null 2>&1; then echo "a chart with no links rendered"; exit 1; fi
	@if helm template ss deploy/chart --set 'links[0].conversation=a' --set 'links[0].channel=C1' >/dev/null 2>&1; then echo "a chart with no statefs.directory rendered"; exit 1; fi
	$(MAKE) lint-gateway

# The gateway chart (docs/SPEC-0002-hosted.md): its required values are
# placeholders for the renders only. Renders: an external Postgres, the
# in-release Postgres, an ingress with TLS and CORS origins, a plain-HTTP
# ingress for a test cluster, the NetworkPolicy off, and the refusals (no
# directory, an ingress with no host or no TLS, an in-release Postgres
# with no password, an external Postgres with no NetworkPolicy peer). scripts/gateway-chart-check.sh reads what the NetworkPolicies and
# the scrape annotations say.
GW_SET = --set statefs.directory=https://directory.example.com --set 'networkPolicy.egress.postgres.to[0].ipBlock.cidr=10.20.30.40/32'

lint-gateway:
	helm lint deploy/gateway-chart $(GW_SET)
	helm template gw deploy/gateway-chart $(GW_SET) >/dev/null
	helm template gw deploy/gateway-chart $(GW_SET) --set postgres.mode=internal --set postgres.internal.password=trial >/dev/null
	helm template gw deploy/gateway-chart $(GW_SET) --set ingress.enabled=true --set ingress.host=slack-gw.example.com --set ingress.tlsSecretName=gw-tls --set 'api.origins={https://statefs.io}' >/dev/null
	helm template gw deploy/gateway-chart $(GW_SET) --set networkPolicy.enabled=false >/dev/null
	helm template gw deploy/gateway-chart $(GW_SET) --set postgres.mode=internal --set postgres.internal.existingSecret=pg >/dev/null
	@if helm template gw deploy/gateway-chart >/dev/null 2>&1; then echo "a gateway chart with no statefs.directory rendered"; exit 1; fi
	@if helm template gw deploy/gateway-chart $(GW_SET) --set ingress.enabled=true >/dev/null 2>&1; then echo "an ingress with no host rendered"; exit 1; fi
	@if helm template gw deploy/gateway-chart $(GW_SET) --set ingress.enabled=true --set ingress.host=slack-gw.example.com >/dev/null 2>&1; then echo "an ingress with no TLS rendered"; exit 1; fi
	helm template gw deploy/gateway-chart $(GW_SET) --set ingress.enabled=true --set ingress.host=slack-gw.localhost --set ingress.plainHTTP=true >/dev/null
	@if helm template gw deploy/gateway-chart $(GW_SET) --set postgres.mode=internal >/dev/null 2>&1; then echo "an in-release Postgres with no password rendered"; exit 1; fi
	@if helm template gw deploy/gateway-chart --set statefs.directory=https://directory.example.com >/dev/null 2>&1; then echo "an external Postgres with no NetworkPolicy peer rendered"; exit 1; fi
	helm template gw deploy/gateway-chart $(GW_SET) --set 'metrics.from[0].namespaceSelector.matchLabels.name=monitoring' >/dev/null
	./scripts/gateway-chart-check.sh

e2e:
	./test/e2e/run.sh

# The gateway's kind end to end (test/e2e/gateway.sh).
e2e-gateway:
	./test/e2e/gateway.sh

# Only the Apache-2.0 statefs packages (the client layer) may be linked, and
# every dependency must be compatible with AGPL-3.0 (scripts/license-check.sh).
license-check:
	./scripts/license-check.sh

# No known vulnerability that the code reaches, in a module or in the
# standard library of the Go that go.mod names.
vuln:
	go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...
