package domain

import (
	"context"
	"errors"
)

// ErrVectorIndex marks a failure of the external vector index. Recall answers
// from its other sources instead of failing.
var ErrVectorIndex = errors.New("vector index unavailable")

// VectorIndex is an external copy of the fact vectors. It only proposes ids: the
// store reads the rows again, with every permission and validity condition, and
// scores them from the vectors it keeps itself. Errors wrap ErrVectorIndex.
type VectorIndex interface {
	// Backend names the product, such as "qdrant".
	Backend() string
	Exists(ctx context.Context, collection string) (bool, error)
	// Create makes an empty collection and drops one of the same name.
	Create(ctx context.Context, collection string, dim int) error
	// Drop succeeds when there is no such collection.
	Drop(ctx context.Context, collection string) error
	// Upsert and Delete return once a search can see the change.
	Upsert(ctx context.Context, collection string, points []VectorPoint) error
	Delete(ctx context.Context, collection string, ids []string) error
	// Search returns the ids nearest to vec among the points of one owner.
	Search(ctx context.Context, collection, owner string, vec []float32, limit int) ([]string, error)
	// Present returns those of ids that the collection holds.
	Present(ctx context.Context, collection string, ids []string) ([]string, error)
	Count(ctx context.Context, collection string) (int, error)
}

// VectorPoint is one fact in the index. It carries no text.
type VectorPoint struct {
	ID     string
	Owner  string
	Vector []float32
}

// VectorOwner is the partition of one user. A search without a complete scope is
// an error, never a search over everybody.
func VectorOwner(s Scope) (string, error) {
	if !IsUUID(s.TenantID) || !IsUUID(s.UserID) {
		return "", errors.New("vector index: incomplete tenant scope")
	}
	return s.TenantID + "/" + s.UserID, nil
}

// VectorTarget is the copy the database is queueing changes for. The zero value
// means none.
type VectorTarget struct {
	Backend    string
	Collection string
	// Ready is false until the vectors stored before the switch are copied.
	Ready bool
	// Retired names replaced collections that may still hold vectors, as
	// "backend/collection".
	Retired []string
}

// VectorChange is one fact whose copy may be stale.
type VectorChange struct {
	TenantID string
	UserID   string
	FactID   string
	Version  int64
}
