package domain

import "strconv"

// CacheVersions are the counters a cached recall is valid for. Cold moves with
// the profile, skills and procedures; Hot with facts, decisions and lessons;
// Journal with every appended event.
type CacheVersions struct {
	Cold, Hot, Journal int64
}

// The keys below are the cache contract across processes. Every key starts with the tenant and carries
// the user: one tenant holds several people's memories, and a purge deletes by
// tenant prefix.

// ColdCacheKey is C2: the rendered skill, procedure and profile blocks.
// selection names the skills and procedure chosen for the query: two questions
// in the same epoch may need different ones. The asserted groups are part of the
// key because they decide what may be selected; the stored ones move the epoch.
func ColdCacheKey(s Scope, epochCold int64, selection string, budget int, policyVersion string) string {
	return "t:" + s.TenantID + ":u:" + s.UserID + ":p:recall:" + s.AgentID +
		":g:" + s.Groups.cacheKey() + ":ce:" + strconv.FormatInt(epochCold, 10) + ":sel:" + selection + ":b:" + strconv.Itoa(budget) + ":pv:" + policyVersion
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

// ExtractionCacheKey is C4: one window under one model, prompt and policy
// version. contentHash covers the ids and the project of the turns, because the
// result cites them.
func ExtractionCacheKey(s Scope, model, promptVersion, policyVersion, contentHash string) string {
	return "t:" + s.TenantID + ":u:" + s.UserID + ":m:" + model + ":prv:" + promptVersion + ":pv:" + policyVersion + ":ch:" + contentHash
}
