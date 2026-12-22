#!/usr/bin/env bash
# Start the Unsloth runtime's OpenAI-compatible server, if this build ships one.
# The desktop UI itself is NOT an OpenAI-compatible endpoint: its /v1/* paths
# answer 401 and only /api/* exists. Prefer the `unsloth run` CLI surface, which
# serves the usual /v1/chat/completions and /v1/embeddings.
#
# Runs in the foreground. It refuses a busy port instead of picking another one,
# and records the server PID in .onemem/local-models/unsloth-<port>.pid so
# stop.sh stops exactly this process. This script does not install Unsloth or
# download weights.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=pidfile.sh
. "$here/pidfile.sh"

chat_model="${ONEMEM_CHAT_MODEL:-}"
embed_model="${ONEMEM_EMBED_MODEL:-}"
port="${ONEMEM_UNSLOTH_PORT:-8888}"
bin="${UNSLOTH_BIN:-unsloth}"

if ! command -v "$bin" >/dev/null 2>&1; then
	echo "unsloth CLI not found; install it yourself (see docs/local-dev-models.md) or set UNSLOTH_BIN" >&2
	exit 1
fi
# `unsloth run` serves exactly one model per process: start it once per model,
# each on its own ONEMEM_UNSLOTH_PORT (for example chat on 8900, embeddings on 8901).
if [ -n "$chat_model" ] && [ -n "$embed_model" ]; then
	echo "set only one of ONEMEM_CHAT_MODEL and ONEMEM_EMBED_MODEL; run this script once per model on separate ports" >&2
	exit 1
fi
model="${chat_model:-$embed_model}"
if [ -z "$model" ]; then
	echo "set ONEMEM_CHAT_MODEL or ONEMEM_EMBED_MODEL to the model to serve" >&2
	exit 1
fi

# --api-only skips the web UI. --disable-tools matters for every request: with
# Unsloth's server-side tools on, a two-word chat prompt costs ~1,960 prompt
# tokens instead of ~15. Extra arguments are passed through, for example
# `--max-seq-length 32768` or `--gguf-variant UD-Q4_K_XL` for a repo id.
args=(run --model "$model" --host 127.0.0.1 --port "$port" --api-only --disable-tools "$@")

refuse_busy_port unsloth "$port"
record_self unsloth "$port" "$bin"
exec "$bin" "${args[@]}"
