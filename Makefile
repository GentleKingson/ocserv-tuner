.PHONY: build test check
build:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o build/ocserv-tuner ./cmd/ocserv-tuner
test:
	go test -timeout 120s ./...
check:
	@files=$$(gofmt -l cmd internal) && { test -z "$$files" || { echo "$$files"; exit 1; }; }
	go vet ./...
	$(MAKE) test
