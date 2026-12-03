#!/bin/sh
set -eu

if [ -z "${X_AUTH_TOKEN:-}" ] || [ -z "${X_CT0:-}" ]; then
  echo "X_AUTH_TOKEN and X_CT0 must be provided as environment variables" >&2
  exit 1
fi

export XSH_CONFIG_DIR="${XSH_CONFIG_DIR:-/tmp/xsh-config}"
mkdir -p "$XSH_CONFIG_DIR"

exec /opt/xsh-mcp/node_modules/.bin/mcp-proxy --port "${PORT:-8080}" --stateless -- xsh mcp
