package postgres_test

import (
	"context"
	"strings"
	"testing"

	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// A dump restored on another server keeps the random id, and new servers hand out
// the same database OIDs, so only the cluster tells the copy from the original.
// The store reads it as the serving role, which is not a superuser.
func TestTheInstanceIDNamesTheCluster(t *testing.T) {
	ctx := context.Background()
	dsn := testpg.DSN(t)
	st, err := postgres.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var cluster string
	if err := testpg.SQL(t, dsn).QueryRow(`SELECT system_identifier::text FROM pg_control_system()`).Scan(&cluster); err != nil {
		t.Fatal(err)
	}
	id, err := st.InstanceID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(id, "-"+cluster) {
		t.Fatalf("instance id %q does not name the cluster %s", id, cluster)
	}

	// An administrator may take the function away; the server still starts.
	admin := testpg.SQL(t, dsn)
	if _, err := admin.Exec(`REVOKE EXECUTE ON FUNCTION pg_control_system() FROM PUBLIC`); err != nil {
		t.Fatal(err)
	}
	without, err := st.InstanceID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if without+"-"+cluster != id {
		t.Fatalf("instance id without the cluster = %q, with it %q", without, id)
	}
}
