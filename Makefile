VERSION ?= dev
LDFLAGS = -X github.com/GentleKingson/ocserv-tuner/internal/report.Version=$(VERSION) -X github.com/GentleKingson/ocserv-tuner/internal/installer.TrustedKey=$(PUBLIC_KEY_DER)
.PHONY: build test check
build:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags '$(LDFLAGS)' -o build/ocserv-tuner ./cmd/ocserv-tuner
test:
	go test -timeout 120s ./...
check:
	@files=$$(gofmt -l cmd internal packaging tests/acceptance) && { test -z "$$files" || { echo "$$files"; exit 1; }; }
	go vet ./...
	$(MAKE) test

.PHONY: clients
clients:
	@set -e; for target in linux/amd64 darwin/amd64 darwin/arm64 windows/amd64; do \
		os=$${target%/*}; arch=$${target#*/}; ext=; if [ "$$os" = windows ]; then ext=.exe; fi; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags '$(LDFLAGS)' -o build/ocserv-tuner-client-$$os-$$arch$$ext ./cmd/ocserv-tuner-client; \
	done

.PHONY: acceptance
DIST ?= trixie
RELEASE ?= latest
acceptance: build
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags '$(LDFLAGS)' -o build/ocserv-tuner-client-linux-amd64 ./cmd/ocserv-tuner-client
	DIST="$(DIST)" RELEASE="$(RELEASE)" bash tests/acceptance/test.sh

.PHONY: dist
dist: VERSION = v0.1.0
dist: build clients
	go run ./cmd/dist "$(VERSION)"
