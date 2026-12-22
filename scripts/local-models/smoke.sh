#!/usr/bin/env bash
# Smoke-test a local OpenAI-compatible server: models list, one chat turn and
# one embedding, printing the vector width so it can be compared with index_meta.
set -euo pipefail

base_url="${ONEMEM_LOCAL_URL:-http://127.0.0.1:8081/v1}"
chat_model="${ONEMEM_CHAT_MODEL:-}"
embed_model="${ONEMEM_EMBED_MODEL:-}"
api_key="${ONEMEM_LOCAL_API_KEY:-}"

auth=()
if [ -n "$api_key" ]; then
	auth=(-H "Authorization: Bearer $api_key")
fi

echo "models:"
curl -fsS "${auth[@]}" "$base_url/models"
echo

if [ -n "$chat_model" ]; then
	echo "chat:"
	curl -fsS "${auth[@]}" -H 'content-type: application/json' \
		-d "{\"model\":\"$chat_model\",\"messages\":[{\"role\":\"user\",\"content\":\"Reply with the single word: ready\"}],\"max_tokens\":8}" \
		"$base_url/chat/completions"
	echo
fi

if [ -n "$embed_model" ]; then
	echo "embedding:"
	curl -fsS "${auth[@]}" -H 'content-type: application/json' \
		-d "{\"model\":\"$embed_model\",\"input\":[\"smoke test\"]}" \
		"$base_url/embeddings"
	echo
fi
