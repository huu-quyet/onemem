package postgres

import (
	"context"
	"fmt"
	"log/slog"
)

// InstanceID identifies this database. The migration draws a random id, which
// separates installations. A clone or a restored dump carries that id along: the
// database OID separates copies inside one PostgreSQL cluster, and the system
// identifier separates clusters, since new clusters hand out the same OIDs. A
// physical copy of a cluster keeps all three.
//
// PostgreSQL lets every role read the system identifier unless an administrator
// takes that away. Such a server still starts, and is told what it loses.
func (s *Store) InstanceID(ctx context.Context) (string, error) {
	var id string
	var cluster bool
	if err := s.pool.QueryRow(ctx, `
		SELECT m.instance_id::text || '-' || d.oid::text, has_function_privilege('pg_control_system()', 'execute')
		FROM onemem.index_meta m, pg_database d
		WHERE m.id = 'default' AND d.datname = current_database()`).Scan(&id, &cluster); err != nil {
		return "", fmt.Errorf("read the database instance id: %w", err)
	}
	if !cluster {
		slog.Warn("may not call pg_control_system(), so a dump restored on another PostgreSQL server looks like this database: give each its own ONEMEM_VECTOR_COLLECTION_PREFIX")
		return id, nil
	}
	var system string
	if err := s.pool.QueryRow(ctx, `SELECT system_identifier::text FROM pg_control_system()`).Scan(&system); err != nil {
		return "", fmt.Errorf("read the cluster identifier: %w", err)
	}
	return id + "-" + system, nil
}
