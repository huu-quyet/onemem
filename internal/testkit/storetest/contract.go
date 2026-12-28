package storetest

import (
	"context"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/usecase/memory"
)

// Store is the full persistence contract this suite checks. Production code
// depends on the smaller interfaces its consumers declare. Implementations run every business
// query inside a tenant-scoped transaction (row level security).
type Store interface {
	Ping(ctx context.Context) error
	// SchemaVersion is the highest migration recorded in the database.
	SchemaVersion(ctx context.Context) (int, error)
	Close()

	AppendEvents(ctx context.Context, s domain.Scope, evs []event.Event, replay bool) (domain.Receipt, error)
	GetSession(ctx context.Context, s domain.Scope, sessionID string) (domain.Session, error)
	SearchSessions(ctx context.Context, s domain.Scope, q domain.SessionQuery) ([]domain.Session, error)
	ListSessions(ctx context.Context, s domain.Scope) ([]domain.Session, error)
	EventsBySession(ctx context.Context, s domain.Scope, sessionID string) ([]event.Event, error)

	RecallFacts(ctx context.Context, s domain.Scope, q domain.Query) ([]domain.FactHit, error)
	// RecallFactsVector ranks current facts by cosine similarity to vec.
	// Implementations must apply the tenant, user, kind and temporal filters
	// before scoring so one tenant's rows can never crowd out another's.
	RecallFactsVector(ctx context.Context, s domain.Scope, q domain.Query, vec []float32) ([]domain.FactHit, error)
	// RecallEvents runs full-text search over the session journal.
	RecallEvents(ctx context.Context, s domain.Scope, q domain.Query) ([]domain.EventHit, error)
	// RecallDecisions runs full-text search over the decisions in force.
	RecallDecisions(ctx context.Context, s domain.Scope, q domain.Query) ([]domain.DecisionHit, error)
	// RecallLessons runs full-text search over the lessons.
	RecallLessons(ctx context.Context, s domain.Scope, q domain.Query) ([]domain.LessonHit, error)
	// RecallDecisionsVector ranks the same decisions by cosine similarity.
	RecallDecisionsVector(ctx context.Context, s domain.Scope, q domain.Query, vec []float32) ([]domain.DecisionHit, error)
	DecisionByID(ctx context.Context, s domain.Scope, id string) (domain.Decision, error)
	SetDecisionEmbedding(ctx context.Context, s domain.Scope, id, model string, vec []float32) error
	// Habits counts the turns in which the user worked with each entity.
	Habits(ctx context.Context, s domain.Scope, q domain.HabitQuery) ([]domain.Habit, error)
	// RecallFactsGraph expands from entities named in the query to facts linked
	// to them through fact_entities, one to two hops. It returns no rows when no
	// fact carries an entity link, so a store that never populated the graph
	// simply contributes nothing to the fusion.
	RecallFactsGraph(ctx context.Context, s domain.Scope, q domain.Query) ([]domain.FactHit, error)
	// RecentQueries returns the newest user turns from sessions other than
	// excludeSessionID, one per session, newest first.
	RecentQueries(ctx context.Context, s domain.Scope, excludeSessionID string, limit int) ([]domain.QuerySample, error)
	// WithSessionLock serializes compaction writes for one session and scope.
	WithSessionLock(ctx context.Context, s domain.Scope, sessionID string, fn func(memory.CompactionTx) error) error
	ListFacts(ctx context.Context, s domain.Scope) ([]domain.FactHit, error)

	Forget(ctx context.Context, s domain.Scope, sel domain.ForgetSelector, dryRun bool) (domain.ForgetResult, error)
	MaxCompactionGeneration(ctx context.Context, s domain.Scope, sessionID string) (int, error)
	InsertAudit(ctx context.Context, s domain.Scope, action, targetType, targetID string, detail map[string]any) error

	Epochs(ctx context.Context, s domain.Scope) (cold, hot int64, err error)
	BumpHot(ctx context.Context, s domain.Scope, n int64) error
	BumpCold(ctx context.Context, s domain.Scope, n int64) error

	// ActiveProfile reads the active profile row, including its typed content.
	ActiveProfile(ctx context.Context, s domain.Scope) (domain.Profile, bool, error)
	// PutProfile writes a new immutable version and activates it in the same
	// transaction, bumping the cold epoch so rendered context is rebuilt.
	PutProfile(ctx context.Context, s domain.Scope, in domain.ProfileInput) (domain.Profile, error)

	// Decisions lists the decision register for the scope, newest first.
	Decisions(ctx context.Context, s domain.Scope, limit int) ([]domain.Decision, error)
	// Lessons lists stored lessons for the scope, newest first.
	Lessons(ctx context.Context, s domain.Scope, limit int) ([]domain.Lesson, error)

	// PutSkill appends a new version of a skill. The status must be draft or
	// shadow: activation is PromoteSkill, which retires the previous active
	// version of the same name in the same transaction.
	PutSkill(ctx context.Context, s domain.Scope, in domain.SkillInput) (domain.Skill, error)
	// SkillByID reads one skill version inside the tenant scope.
	SkillByID(ctx context.Context, s domain.Scope, id string) (domain.Skill, error)
	// ListSkills lists skill versions newest first, filtered by q.
	ListSkills(ctx context.Context, s domain.Scope, q domain.RegistryQuery) ([]domain.Skill, error)
	// SearchSkills ranks skills against text, or by cosine similarity to vec
	// when vec is non-empty. Filters from q (status, agent, domain) apply first.
	SearchSkills(ctx context.Context, s domain.Scope, q domain.RegistryQuery, text string, vec []float32) ([]domain.SkillHit, error)
	// SetSkillEmbedding stores the vector and model of one skill version. Like
	// SetFactEmbedding it writes only a row that is still live (not deprecated)
	// and still lacks a vector, and reports ErrNotFound otherwise, so a
	// concurrent worker or a deprecation in between never gets overwritten.
	SetSkillEmbedding(ctx context.Context, s domain.Scope, id, model string, vec []float32) error
	// PromoteSkill activates one draft or shadow version.
	PromoteSkill(ctx context.Context, s domain.Scope, id string) (domain.Skill, error)
	// DeprecateSkill retires one skill version in any state.
	DeprecateSkill(ctx context.Context, s domain.Scope, id string) (domain.Skill, error)

	// PutProcedure appends a new version of a procedure; status rules match
	// PutSkill.
	PutProcedure(ctx context.Context, s domain.Scope, in domain.ProcedureInput) (domain.Procedure, error)
	// ProcedureByID reads one procedure version inside the tenant scope.
	ProcedureByID(ctx context.Context, s domain.Scope, id string) (domain.Procedure, error)
	// ListProcedures lists procedure versions newest first, filtered by q.
	ListProcedures(ctx context.Context, s domain.Scope, q domain.RegistryQuery) ([]domain.Procedure, error)
	// SearchProcedures ranks procedures against text, or by cosine similarity
	// to vec when vec is non-empty.
	SearchProcedures(ctx context.Context, s domain.Scope, q domain.RegistryQuery, text string, vec []float32) ([]domain.ProcedureHit, error)
	// SetProcedureEmbedding stores the vector and model of one procedure
	// version (text: ProcedureEmbeddingText). The live-row and no-overwrite
	// guards match SetSkillEmbedding.
	SetProcedureEmbedding(ctx context.Context, s domain.Scope, id, model string, vec []float32) error
	// PendingRegistryEmbeddings lists skill and procedure versions that are not
	// deprecated and still lack a vector, oldest first. Like PendingEmbeddings it
	// is a cross-tenant call that returns coordinates only.
	PendingRegistryEmbeddings(ctx context.Context, limit int) ([]domain.RegistryWorkItem, error)
	// PromoteProcedure activates one draft or shadow version. It refuses a
	// version whose evidence is below the gate; a shared one must also have worked
	// for gate.MinUsers different users.
	PromoteProcedure(ctx context.Context, s domain.Scope, id string, gate domain.PromoteGate) (domain.Procedure, error)
	// DeprecateProcedure retires one procedure version in any state.
	DeprecateProcedure(ctx context.Context, s domain.Scope, id string) (domain.Procedure, error)

	// StartProcedureRun records a run in state running. It links the events that
	// triggered the execution but never touches the procedure counters.
	StartProcedureRun(ctx context.Context, s domain.Scope, in domain.ProcedureRunInput) (domain.ProcedureRun, error)
	// FinishProcedureRun closes one run and moves the procedure's shadow
	// counters. A run can be finished once; a second finish is a no-op that
	// returns the stored row.
	FinishProcedureRun(ctx context.Context, s domain.Scope, runID string, in domain.ProcedureRunFinish) (domain.ProcedureRun, error)
	// ProcedureRuns lists runs of one procedure, newest first.
	ProcedureRuns(ctx context.Context, s domain.Scope, procedureID string, limit int) ([]domain.ProcedureRun, error)

	// ReplaceEpisodes rebuilds the task windows of one session: it drops the
	// episodes currently stored for that session and inserts eps. It is the
	// only writer, so a rebuild is idempotent.
	ReplaceEpisodes(ctx context.Context, s domain.Scope, sessionID string, eps []domain.EpisodeInput) (int, error)
	// ListEpisodes lists task windows newest first, optionally of one session.
	ListEpisodes(ctx context.Context, s domain.Scope, q domain.EpisodeQuery) ([]domain.Episode, error)

	// DueForPurge lists tenants that still hold short-retention rows older than
	// olderThan. It is the one content-free cross-tenant call in the purge loop.
	DueForPurge(ctx context.Context, olderThan time.Duration, limit int) ([]string, error)
	// PurgeShortRetention redacts up to batch short-retention facts and events
	// for one tenant, never touching privacy.retention_class = 'legal_hold'.
	PurgeShortRetention(ctx context.Context, tenantID string, batch int, olderThan time.Duration) (domain.PurgeResult, error)

	// IndexMeta is the deployment-wide vector configuration. It has no tenant:
	// one deployment uses one embedding model at one dimension.
	IndexMeta(ctx context.Context) (domain.IndexMeta, error)
	// PendingEmbeddings lists facts that still need a vector, oldest first.
	PendingEmbeddings(ctx context.Context, limit int) ([]domain.WorkItem, error)
	// DeferEmbedding takes a row that could not be embedded out of the queue for
	// a while. kind is domain.EmbeddingKindFact or a registry kind.
	DeferEmbedding(ctx context.Context, s domain.Scope, kind, id string) error
	// SetFactEmbedding stores vec for one fact without touching the epoch; the
	// worker bumps the hot epoch once per user after a batch commits.
	SetFactEmbedding(ctx context.Context, s domain.Scope, factID, model string, vec []float32) error
	// FactStatement returns the text of one live fact inside the tenant scope.
	FactStatement(ctx context.Context, s domain.Scope, factID string) (string, error)

	// LookupIdempotency returns the unexpired record for (tenant, endpoint, key).
	LookupIdempotency(ctx context.Context, s domain.Scope, endpoint, key string) (domain.IdempotencyRecord, bool, error)
	// SaveIdempotency keeps rec for ttl. An unexpired row for the same key is
	// left alone (first writer wins); an expired one is replaced.
	SaveIdempotency(ctx context.Context, s domain.Scope, endpoint, key string, rec domain.IdempotencyRecord, ttl time.Duration) error

	// InsertCandidate stores a proposal. It reports created=false when the
	// dedupe key already exists for the user, in any status, so a retried
	// window cannot duplicate a candidate. It returns ErrForgottenSource and
	// writes nothing when a source event is missing or redacted: a window read
	// before a forget must not park the forgotten text in the review queue.
	InsertCandidate(ctx context.Context, s domain.Scope, in domain.CandidateInput) (bool, error)
	// Candidates lists proposals in one status, newest first. An empty status
	// lists every status.
	Candidates(ctx context.Context, s domain.Scope, status string, limit int) ([]domain.Candidate, error)
	// CandidateByID reads one proposal inside the tenant scope.
	CandidateByID(ctx context.Context, s domain.Scope, id string) (domain.Candidate, error)
	// AcceptCandidate applies one proposal as a fact in a single transaction:
	// it re-checks that no source event was forgotten, merges or supersedes per
	// the memory-model rules, marks the candidate accepted and bumps the hot
	// epoch. A second accept of the same candidate is a no-op.
	AcceptCandidate(ctx context.Context, s domain.Scope, id string, in domain.FactInput) (domain.ConsolidationResult, error)
	// RejectCandidate closes a pending proposal and records why.
	RejectCandidate(ctx context.Context, s domain.Scope, id, reason string) error

	// EnqueueJob queues one extraction window. There is at most one open job per
	// user and kind, so a burst never queues a window per turn. When one is open
	// the request is absorbed without losing turns: a queued job of the same
	// session is widened to cover the new window; otherwise (the open job is
	// running, or belongs to another session) the window is parked as a
	// follow-up that the next claim turns into a job once the open one ends. The
	// open job's id is returned in both cases.
	EnqueueJob(ctx context.Context, s domain.Scope, in domain.JobInput) (string, error)
	// ClaimJobs leases up to limit jobs for owner. It is the one cross-tenant
	// call: implementations return only coordinates, never content. Before
	// leasing it fails expired leases that already used MaxJobAttempts and turns
	// parked follow-ups into jobs for users with no open job. A queued job whose
	// retry time is in the future is skipped.
	ClaimJobs(ctx context.Context, owner, kind string, limit int, lease time.Duration) ([]domain.JobClaim, error)
	// Job reads one job inside the tenant scope, so a worker that claimed a
	// coordinate can recover the window it covers.
	Job(ctx context.Context, s domain.Scope, jobID string) (domain.Job, error)
	// FinishJob records the outcome of a leased job.
	FinishJob(ctx context.Context, s domain.Scope, jobID, owner, status string, stats map[string]any, jobErr string) error
	// RetryJob returns a leased job to the queue after a failure. It stays the
	// user's open job (so later turns keep widening it or waiting behind it) and
	// is not claimed again before notBefore.
	RetryJob(ctx context.Context, s domain.Scope, jobID, owner string, notBefore time.Time, stats map[string]any, jobErr string) error

	// DecayFacts lowers the confidence of the user's live facts by age, at most
	// limit rows per call, and reports how many changed. See FactDecay.
	DecayFacts(ctx context.Context, s domain.Scope, d domain.FactDecay, limit int) (int, error)

	// TakeBudget atomically charges tokens against a daily budget and reports
	// whether the charge fit. Two workers cannot both fit under the limit.
	TakeBudget(ctx context.Context, s domain.Scope, capability string, day time.Time, tokens, budget int64) (bool, error)
	// BudgetUsed reads the tokens already charged for a day.
	BudgetUsed(ctx context.Context, s domain.Scope, capability string, day time.Time) (int64, error)
}
