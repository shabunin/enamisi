GO ?= go
BIN := bin/charm-ide
PREFIX ?= $(HOME)/.local

.PHONY: build install test race lint cross check clean

build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags="-s -w" -o $(BIN) ./cmd/charm-ide

install: build
	install -Dm755 $(BIN) $(PREFIX)/bin/charm-ide

test:
	$(GO) test ./...

race:
	$(GO) test -race ./...

lint:
	@test -z "$$(gofmt -l .)" || { gofmt -l .; echo "run gofmt -w ."; exit 1; }
	$(GO) vet ./...

cross:
	GOOS=windows $(GO) vet ./...
	GOOS=darwin $(GO) vet ./...
	GOOS=linux GOARCH=arm64 $(GO) vet ./...

check: lint cross test

clean:
	rm -rf bin
