# syntax=docker/dockerfile:1

# The binary is static Go, so the build stage runs on the build machine's own
# platform and cross-compiles: multi-arch builds don't need emulation.
FROM --platform=$BUILDPLATFORM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go test ./...
# Release builds pass the version from the Git tag (e.g. 1.2.3).
ARG VERSION=0.0.0-dev
ARG TARGETOS
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
      -ldflags "-s -w -X github.com/tomkp/freeagent-mcp/internal/tools.Version=${VERSION}" \
      -o /out/freeagent-mcp ./cmd/freeagent-mcp \
 && mkdir -p /out/data

# Distroless: no shell, no package manager, just CA certificates, tzdata and a
# non-root user (65532).
FROM gcr.io/distroless/static-debian12:nonroot
LABEL org.opencontainers.image.title="freeagent-mcp" \
      org.opencontainers.image.description="MCP server for FreeAgent" \
      org.opencontainers.image.source="https://github.com/tomkp/freeagent-mcp" \
      org.opencontainers.image.licenses="MIT"
COPY --from=build /out/freeagent-mcp /freeagent-mcp
# Tokens live here; mount a volume so logins survive restarts (refresh tokens rotate).
COPY --from=build --chown=65532:65532 /out/data /data
# Inside the container the server must listen on all interfaces for a published port to
# reach it (the binary itself defaults to 127.0.0.1). MCP_AUTH_TOKEN is still required, and
# the login listener should be published on loopback: -p 127.0.0.1:8976:8976.
ENV MCP_TRANSPORT=http \
    MCP_HTTP_HOST=0.0.0.0 \
    MCP_HTTP_PORT=8080 \
    FREEAGENT_TOKEN_FILE=/data/tokens.json \
    FREEAGENT_LOGIN_LISTEN=0.0.0.0:8976
USER nonroot:nonroot
VOLUME /data
EXPOSE 8080 8976
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 CMD ["/freeagent-mcp", "healthcheck"]
ENTRYPOINT ["/freeagent-mcp"]
