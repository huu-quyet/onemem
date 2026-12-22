package cache

import "strconv"

// EmbeddingKey is C5: an embedding keyed by the model, its width, whether the
// text is a query or a document, the prefix template version, the index version
// and the hash of the exact text sent to the provider. Tenant and user are part
// of the key because a shared vector is only reusable inside one tenant's
// policy; the hash covers the prefixed input so a template change misses.
func EmbeddingKey(tenant, model string, dim int, kind, prefixVersion string, indexVersion int64, contentHash string) string {
	return "t:" + tenant + ":e:" + model + ":d:" + strconv.Itoa(dim) + ":r:" + kind +
		":pv:" + prefixVersion + ":g:" + strconv.FormatInt(indexVersion, 10) +
		":ch:" + contentHash
}
