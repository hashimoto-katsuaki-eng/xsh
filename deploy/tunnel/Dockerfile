# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM golang:1.24-bookworm AS build
WORKDIR /src

ARG XSH_REPOSITORY=https://github.com/hashimoto-katsuaki-eng/xsh.git
ARG XSH_COMMIT=01bb2f049734ca1252b25af8ae8a5102b6689730
ARG TARGETARCH

RUN git clone "$XSH_REPOSITORY" . \
  && git checkout --detach "$XSH_COMMIT" \
  && test "$(git rev-parse HEAD)" = "$XSH_COMMIT" \
  && mkdir -p /src/.gotmp \
  && CGO_ENABLED=0 GOOS=linux GOARCH="${TARGETARCH:-$(go env GOARCH)}" GOTMPDIR=/src/.gotmp go build \
    -trimpath -buildvcs=false \
    -ldflags="-s -w" \
    -o /out/xsh \
    main.go

FROM --platform=$BUILDPLATFORM node:22-bookworm-slim AS node-deps
COPY container/package.json container/package-lock.json /opt/xsh-mcp/
RUN cd /opt/xsh-mcp \
  && npm ci --omit=dev \
  && npm cache clean --force

FROM node:22-bookworm-slim
COPY --from=node-deps /opt/xsh-mcp /opt/xsh-mcp
COPY --from=build /out/xsh /usr/local/bin/xsh
COPY container-entrypoint.sh /usr/local/bin/xsh-mcp-entrypoint
RUN chmod +x /usr/local/bin/xsh /usr/local/bin/xsh-mcp-entrypoint

EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/xsh-mcp-entrypoint"]
