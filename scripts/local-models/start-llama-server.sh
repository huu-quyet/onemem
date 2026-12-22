#!/usr/bin/env bash
# Start llama.cpp's server with a chat model and an embedding model on one port.
# Both live in VRAM at once, so pick quantizations that fit together.
#
# Runs in the foreground. It refuses a busy port instead of picking another one,
# and records the server PID in .onemem/local-models/llama-server-<port>.pid so
# stop.sh stops exactly this process.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=pidfile.sh
. "$here/pidfile.sh"

chat_model="${ONEMEM_CHAT_GGUF:-}"
embed_model="${ONEMEM_EMBED_GGUF:-}"
port="${ONEMEM_LOCAL_PORT:-8081}"
bin="${LLAMA_SERVER_BIN:-llama-server}"

if [ -z "$chat_model" ]; then
	echo "set ONEMEM_CHAT_GGUF to a chat GGUF file" >&2
	exit 1
fi
if [ -z "$embed_model" ]; then
	echo "set ONEMEM_EMBED_GGUF to an embedding GGUF file" >&2
	exit 1
fi
if ! command -v "$bin" >/dev/null 2>&1; then
	echo "$bin not found; set LLAMA_SERVER_BIN" >&2
	exit 1
fi

refuse_busy_port llama-server "$port"
record_self llama-server "$port" "$bin"
exec "$bin" --model "$chat_model" --embedding-model "$embed_model" \
	--host 127.0.0.1 --port "$port" --no-webui --metrics
