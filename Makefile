VERSION ?= dev
GOARCH ?= $(shell go env GOHOSTARCH)
LDFLAGS = -X github.com/GentleKingson/ocserv-tuner/internal/report.Version=$(VERSION) -X github.com/GentleKingson/ocserv-tuner/internal/installer.TrustedKey=$(PUBLIC_KEY_DER)
.PHONY: build test check dist
build:
	CGO_ENABLED=0 GOOS=linux GOARCH=$(GOARCH) go build -trimpath -ldflags '$(LDFLAGS)' -o build/ocserv-tuner ./cmd/ocserv-tuner
test:
	go test -timeout 120s ./...
check:
	@files=$$(gofmt -l cmd internal packaging) && { test -z "$$files" || { echo "$$files"; exit 1; }; }
	go vet ./...
	$(MAKE) test

dist: VERSION = v0.1.0
dist:
	@set -e; for arch in amd64 arm64; do \
		CGO_ENABLED=0 GOOS=linux GOARCH=$$arch go build -trimpath -ldflags '$(LDFLAGS)' -o build/ocserv-tuner-linux-$$arch ./cmd/ocserv-tuner; \
	done
	go run ./cmd/dist "$(VERSION)"
