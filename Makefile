GO ?= go
BIN := bin/enamisi
PREFIX ?= $(HOME)/.local

.PHONY: build install test race fuzz lint cross check clean

build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags="-s -w" -o $(BIN) ./cmd/enamisi

install: build
	install -d $(PREFIX)/bin
	install -m755 $(BIN) $(PREFIX)/bin/enamisi

test:
	$(GO) test ./...

race:
	$(GO) test -race ./...

# Each fuzz target for FUZZTIME. What one finds is written to the testdata of its package, and
# every go test runs it again from then on.
FUZZTIME ?= 30s
FUZZ := ./cmd/enamisi:FuzzInputDecoder ./internal/term:FuzzScreen ./internal/editor:FuzzVimKeys \
	./internal/debugger:FuzzDebuggerOutput ./internal/search:FuzzLines

fuzz:
	@set -e; for t in $(FUZZ); do \
		echo "== $${t#*:}"; \
		$(GO) test $${t%%:*} -run '^$$' -fuzz "^$${t#*:}$$" -fuzztime $(FUZZTIME); \
	done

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
