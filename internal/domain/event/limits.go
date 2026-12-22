package event

// Contract limits from docs/event-envelope.md §1 and docs/api.md §Limits.
const (
	MaxEnvelopeBytes   = 8 * 1024
	MaxContentBytes    = 256 * 1024
	MaxExtraBytes      = 8 * 1024
	MaxToolInputBytes  = 32 * 1024
	MaxExtraKeys       = 32
	MaxTags            = 32
	MaxBatchEvents     = 100
	MaxBatchBytes      = 8 * 1024 * 1024
	MaxSourceEventIDs  = 128
	MaxSkewHours       = 24
	maxCompactionParts = 3
)
