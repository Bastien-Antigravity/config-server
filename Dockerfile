# === BUILD STAGE ===
FROM golang:1.25-alpine AS builder

LABEL org.opencontainers.image.source="https://github.com/Bastien-Antigravity/config-server"

# Install build dependencies
RUN apk add --no-cache git ca-certificates tzdata

ENV GOPRIVATE="github.com/Bastien-Antigravity/*" \
    GOWORK=off

WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=secret,id=fleet_token \
    set -eu; \
    if [ -s /run/secrets/fleet_token ]; then \
      export GIT_CONFIG_GLOBAL=/tmp/fleet.gitconfig; \
      TOKEN=$(tr -d '[:space:]' < /run/secrets/fleet_token); \
      git config --file "$GIT_CONFIG_GLOBAL" url."https://x-access-token:${TOKEN}@github.com/Bastien-Antigravity/".insteadOf "https://github.com/Bastien-Antigravity/"; \
    fi; \
    trap 'rm -f /tmp/fleet.gitconfig' EXIT; \
    retry() { n=0; until "$@"; do n=$((n + 1)); [ "$n" -ge 4 ] && return 1; echo "Download failed (attempt $n/4), retrying in $((n * 5))s..." >&2; sleep $((n * 5)); done; }; \
    retry go mod download && \
    go mod verify

COPY . .

RUN VERSION=$(tr -d '[:space:]' < VERSION.txt) && test -n "${VERSION}" && \
    CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w -X 'github.com/Bastien-Antigravity/microservice-toolbox/go/pkg/version.BuildVersion=${VERSION}'" -o /config-server-bin ./cmd/config-server

# === RUNTIME STAGE ===
FROM alpine:3.20

LABEL org.opencontainers.image.source="https://github.com/Bastien-Antigravity/config-server"

# Install runtime dependencies
RUN apk add --no-cache ca-certificates tzdata

WORKDIR /config-server

# Copy binary and VERSION.txt from builder stage
COPY --from=builder /config-server-bin /config-server/config-server
COPY --from=builder /src/VERSION.txt /config-server/VERSION.txt

# Set the entrypoint
ENTRYPOINT ["/config-server/config-server"]
