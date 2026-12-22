package postgres

import (
	"context"
	"fmt"
)

// InstanceID identifies this database. The migration draws a random id, which
// separates servers; the database OID separates copies inside one server, since
// a clone or a restore into a new database carries the same random id.
func (s *Store) InstanceID(ctx context.Context) (string, error) {
	var id string
	if err := s.pool.QueryRow(ctx, `
		SELECT m.instance_id::text || '-' || d.oid::text
		FROM onemem.index_meta m, pg_database d
		WHERE m.id = 'default' AND d.datname = current_database()`).Scan(&id); err != nil {
		return "", fmt.Errorf("read the database instance id: %w", err)
	}
	return id, nil
}
