VERSION ?= 0.0.0-dev
LDFLAGS := -s -w -X github.com/tomkp/freeagent-mcp/internal/tools.Version=$(VERSION)
export CGO_ENABLED := 0

.PHONY: build dist bundle icon site shots test lint vuln docs docs-check image clean sandbox-check sandbox-check-writes

build:
	go build -trimpath -ldflags "$(LDFLAGS)" -o bin/freeagent-mcp ./cmd/freeagent-mcp

# Release archives for every platform, with checksums, in dist/. The release workflow runs
# this with VERSION set from the tag.
PLATFORMS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64

dist:
	rm -rf dist && mkdir -p dist
	@set -e; for p in $(PLATFORMS); do \
		os=$${p%/*}; arch=$${p#*/}; name=freeagent-mcp_$(VERSION)_$${os}_$${arch}; ext=; \
		[ $$os = windows ] && ext=.exe; \
		echo $$name; mkdir -p dist/$$name; \
		GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags "$(LDFLAGS)" -o dist/$$name/freeagent-mcp$$ext ./cmd/freeagent-mcp; \
		cp LICENSE README.md CHANGELOG.md dist/$$name/; \
		if [ $$os = windows ]; then (cd dist && zip -qr $$name.zip $$name); \
		else tar -C dist -czf dist/$$name.tar.gz $$name; fi; \
		rm -r dist/$$name; \
	done
	cd dist && shasum -a 256 freeagent-mcp_* > checksums.txt

# The MCP Bundle that Claude Desktop installs with a double-click: one file for macOS
# (a universal binary, ad-hoc signed) and Windows, written to dist/freeagent-mcp.mcpb. The
# name carries no version so that releases/latest/download/freeagent-mcp.mcpb always works.
# It needs lipo and codesign, so it is built on a Mac. Windows on Arm runs the amd64
# binary under emulation.
bundle:
	rm -rf dist/bundle && mkdir -p dist/bundle/server
	@set -e; for arch in amd64 arm64; do \
		GOOS=darwin GOARCH=$$arch go build -trimpath -ldflags "$(LDFLAGS)" -o dist/bundle/freeagent-mcp-$$arch ./cmd/freeagent-mcp; \
	done
	lipo -create -output dist/bundle/server/freeagent-mcp dist/bundle/freeagent-mcp-amd64 dist/bundle/freeagent-mcp-arm64
	rm dist/bundle/freeagent-mcp-amd64 dist/bundle/freeagent-mcp-arm64
	codesign --sign - --force dist/bundle/server/freeagent-mcp
	GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/bundle/server/freeagent-mcp.exe ./cmd/freeagent-mcp
	go run ./cmd/gen-tool-docs -manifest $(VERSION) > dist/bundle/manifest.json
	cp LICENSE packaging/icon.png dist/bundle/
	rm -f dist/freeagent-mcp.mcpb
	cd dist/bundle && zip -qr -X -9 ../freeagent-mcp.mcpb .
	rm -r dist/bundle

# Renders the bundle's icon from its SVG source (needs rsvg-convert, from librsvg).
icon:
	rsvg-convert -w 512 -h 512 packaging/icon.svg -o packaging/icon.png

# Renders the README's pictures of the website's examples into site/shots/ (needs Chrome
# and Python's Pillow). The examples themselves are in site/index.html; their figures are
# made up.
shots:
	python3 packaging/screenshots/render.py

# Serves the website in site/ at http://127.0.0.1:8791 for a look before it is published.
site:
	cp packaging/icon.svg packaging/icon.png site/
	cd site && python3 -m http.server 8791 --bind 127.0.0.1

test:
	go test ./...

lint:
	gofmt -l . | (! grep .) || (echo "Run gofmt -w ." && exit 1)
	go vet ./...

# Known vulnerabilities in the Go version and dependencies that this code actually reaches.
vuln:
	go run golang.org/x/vuln/cmd/govulncheck@v1.10.0 ./...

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
	rm -rf bin dist
