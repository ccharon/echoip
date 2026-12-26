DOCKER ?= docker
DOCKER_IMAGE ?= ccharon/echoip

.PHONY: all test test-race vet check-fmt lint vulncheck install docker-build docker-login docker-test docker-push docker-run run

all: lint test install

# The tag the Dockerfile builds with, so the tests cover what is shipped.
TEST_TAGS = -tags nethttpomithttp2

test:
	go test $(TEST_TAGS) ./...

# Needs cgo and is slower, so CI runs it and make test stays quick.
test-race:
	go test -race $(TEST_TAGS) ./...

vet:
	go vet ./...

check-fmt:
	bash -c "diff --line-format='%L' <(echo -n) <(gofmt -d -s .)"

lint: check-fmt vet

# Pinned, because CI runs it. Dependabot does not see this line.
vulncheck:
	go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...

install:
	go install -ldflags "-X main.version=$(VERSION)" ./...

# The classic builder does not fill BUILDPLATFORM in, and an empty value is
# rejected.
BUILDPLATFORM ?= $(shell $(DOCKER) version -f '{{.Server.Os}}/{{.Server.Arch}}')

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)

docker-build:
	$(DOCKER) build --build-arg BUILDPLATFORM=$(BUILDPLATFORM) --build-arg VERSION=$(VERSION) -t $(DOCKER_IMAGE) .

# ./data belongs to the caller, so the container runs as the caller to write
# to it. Rootless Docker and podman remap the IDs, which this does not cover.
DOCKER_DATA = --user $(shell id -u):$(shell id -g) --volume "$(CURDIR)/data:/opt/echoip/data"

# The password comes from the environment and goes in through stdin, so it is
# not part of any command line.
docker-login:
	@printf '%s' "$$DOCKER_PASSWORD" | $(DOCKER) login --username "$(DOCKER_USERNAME)" --password-stdin

# One shell block, so the target fails when the service does not answer.
# Without credentials the binary exits at startup, which the loop notices
# instead of waiting out the limit. The container is created first, so its id
# is known even when it does not start: the trap removes it on every way out,
# Ctrl-C included, after its log could still be read.
docker-test:
	@mkdir -p data; set -u; \
	id=$$($(DOCKER) create $(DOCKER_DATA) --env MAXMIND_ACCOUNT_ID --env GEOIP_LICENSE_KEY --publish-all $(DOCKER_IMAGE)) || exit 1; \
	trap '$(DOCKER) rm --force "$$id" > /dev/null 2>&1' EXIT; \
	trap 'exit 130' INT TERM; \
	ok=1; \
	if $(DOCKER) start "$$id" > /dev/null; then \
		for i in $$(seq 1 30); do \
			$(DOCKER) inspect -f '{{.State.Running}}' "$$id" 2>/dev/null | grep -q true || { echo "container exited"; break; }; \
			port=$$($(DOCKER) port "$$id" 8080/tcp 2>/dev/null | head -n 1 | cut -d: -f2); \
			if [ -n "$$port" ] && curl -fsS -m 2 "localhost:$$port/health" > /dev/null 2>&1; then ok=0; break; fi; \
			sleep 1; \
		done; \
	else \
		echo "container did not start"; \
	fi; \
	if [ $$ok -ne 0 ]; then echo "service did not answer on /health, its log:"; $(DOCKER) logs "$$id" 2>&1 | tail -n 20; fi; \
	exit $$ok

docker-push: docker-test docker-login
	$(DOCKER) push $(DOCKER_IMAGE)

docker-run:
	mkdir -p data
	$(DOCKER) run $(DOCKER_DATA) --env MAXMIND_ACCOUNT_ID --env GEOIP_LICENSE_KEY --publish 127.0.0.1:8080:8080 $(DOCKER_IMAGE)

run:
	go run ./cmd/echoip -l 127.0.0.1:8080 -a data/GeoLite2-ASN.mmdb -c data/GeoLite2-City.mmdb -r -C 1000 -H X-Real-IP
