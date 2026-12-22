package memory

import (
	"context"

	"github.com/huu-quyet/onemem/internal/domain"
)

// RebuildEpisodes projects one session's journal into task windows and replaces
// the stored rows for that session. The projection is pure and the writer
// replaces by session, so a second rebuild over the same journal produces the
// same rows instead of appending a second copy.
func RebuildEpisodes(ctx context.Context, st EpisodeStore, scope domain.Scope, sessionID string) (int, error) {
	evs, err := st.EventsBySession(ctx, scope, sessionID)
	if err != nil {
		return 0, err
	}
	n, err := st.ReplaceEpisodes(ctx, scope, sessionID, domain.BuildEpisodes(scope, evs))
	if err != nil {
		return 0, err
	}
	if n > 0 {
		// Episodes are not rendered into the context today, but the cold epoch
		// already guards every derived block; bumping it keeps a future reader
		// from serving rows that no longer exist.
		_ = st.BumpCold(ctx, scope, 1)
	}
	return n, nil
}
