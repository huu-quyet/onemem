package postgres

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/domain/identity"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

func TestJITConcurrent(t *testing.T) {
	ctx := context.Background()
	dsn := testpg.DSN(t)
	st, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	issuer := "https://issuer.test"
	ext := "conc-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:8]

	const workers = 8
	var wg sync.WaitGroup
	results := make([][2]string, workers)
	errs := make([]error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			tid, uid, err := st.JIT(ctx, issuer, ext, "same-subject")
			if err == identity.ErrConflict {
				link, lerr := st.Links(ctx, issuer, ext, "same-subject")
				if lerr == nil {
					tid, uid, err = link.TenantID, link.UserID, nil
				}
			}
			results[i] = [2]string{tid, uid}
			errs[i] = err
		}(i)
	}
	wg.Wait()

	first := results[0]
	for i, err := range errs {
		if err != nil {
			t.Fatalf("worker %d: %v", i, err)
		}
		if results[i] != first {
			t.Fatalf("worker %d got %v, want %v", i, results[i], first)
		}
	}
	if first[0] == "" || first[1] == "" {
		t.Fatal("empty ids")
	}
}
