VERSION ?= 0.0.0-dev
LDFLAGS := -s -w -X github.com/tomkp/freeagent-mcp/internal/tools.Version=$(VERSION)
export CGO_ENABLED := 0

.PHONY: build test lint docs docs-check image clean sandbox-check sandbox-check-writes

build:
	go build -trimpath -ldflags "$(LDFLAGS)" -o bin/freeagent-mcp ./cmd/freeagent-mcp

test:
	go test ./...

lint:
	gofmt -l . | (! grep .) || (echo "Run gofmt -w ." && exit 1)
	go vet ./...

docs:
	go run ./cmd/gen-tool-docs

docs-check:
	go run ./cmd/gen-tool-docs -check

image:
	docker build --build-arg VERSION=$(VERSION) -t freeagent-mcp:$(VERSION) .

# Run the tools against the FreeAgent sandbox (settings from .env.sandbox; log in first).
sandbox-check:
	go run ./cmd/sandbox-check

sandbox-check-writes:
	go run ./cmd/sandbox-check -writes

clean:
	rm -rf bin
