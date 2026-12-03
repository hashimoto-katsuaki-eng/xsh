# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM golang:1.24-bookworm AS build
WORKDIR /src

ARG TARGETARCH

COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN mkdir -p /src/.gotmp \
  && CGO_ENABLED=0 GOOS=linux GOARCH="${TARGETARCH:-$(go env GOARCH)}" GOTMPDIR=/src/.gotmp go build \
    -trimpath -buildvcs=false \
    -ldflags="-s -w" \
    -o /out/xsh \
    main.go

FROM --platform=$BUILDPLATFORM node:22-bookworm-slim AS node-deps
COPY deploy/tunnel/container/package.json deploy/tunnel/container/package-lock.json /opt/xsh-mcp/
RUN cd /opt/xsh-mcp \
  && npm ci --omit=dev \
  && npm cache clean --force

FROM node:22-bookworm-slim
RUN apt-get update \
  && apt-get install -y --no-install-recommends ca-certificates \
  && rm -rf /var/lib/apt/lists/*
COPY --from=node-deps /opt/xsh-mcp /opt/xsh-mcp
COPY --from=build /out/xsh /usr/local/bin/xsh
COPY deploy/tunnel/container-entrypoint.sh /usr/local/bin/xsh-mcp-entrypoint
RUN chmod +x /usr/local/bin/xsh /usr/local/bin/xsh-mcp-entrypoint

EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/xsh-mcp-entrypoint"]
