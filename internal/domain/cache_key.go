package domain

import "strconv"

// The keys below are the cache contract across processes
// (docs/context-pipeline.md §4). Every key starts with the tenant and carries
// the user: one tenant holds several people's memories, and a purge deletes by
// tenant prefix.

// ColdCacheKey is C2: the rendered skill, procedure and profile blocks.
// selection names the skills and procedure chosen for the query: two questions
// in the same epoch may need different ones.
func ColdCacheKey(s Scope, epochCold int64, selection string, budget int, policyVersion string) string {
	return "t:" + s.TenantID + ":u:" + s.UserID + ":p:recall:" + s.AgentID +
		":ce:" + strconv.FormatInt(epochCold, 10) + ":sel:" + selection + ":b:" + strconv.Itoa(budget) + ":pv:" + policyVersion
}

// RetrievalCacheKey is C3: the fused items of one query. The scope key keeps a
// project's narrowed policy and facts from a request outside the project.
func RetrievalCacheKey(s Scope, queryHash, indexVersion, filters, policyVersion string) string {
	return "t:" + s.TenantID + ":u:" + s.UserID + ":sk:" + s.ScopeKey + ":qh:" + queryHash +
		":iv:" + indexVersion + ":f:" + filters + ":pv:" + policyVersion
}

// SemanticCacheKey is C6: the longer-lived recall results of tenants that opt
// in. The agent is part of the key.
func SemanticCacheKey(s Scope, queryHash, indexVersion, filters, policyVersion string) string {
	return "t:" + s.TenantID + ":u:" + s.UserID + ":a:" + s.AgentID + ":sk:" + s.ScopeKey + ":c6:qh:" + queryHash +
		":iv:" + indexVersion + ":f:" + filters + ":pv:" + policyVersion
}

// ExtractionCacheKey is C4. It is content-addressed: the same window, model and
// prompt version give the same key.
func ExtractionCacheKey(s Scope, model, promptVersion, contentHash string) string {
	return "t:" + s.TenantID + ":u:" + s.UserID + ":m:" + model + ":prv:" + promptVersion + ":ch:" + contentHash
}
