package catalog

import (
	"context"
	"fmt"
)

func (s *Store) ensureTVColumns(ctx context.Context) error {
	for _, column := range []struct {
		name string
		spec string
	}{
		{"series_id", "TEXT NOT NULL DEFAULT ''"},
		{"season_id", "TEXT NOT NULL DEFAULT ''"},
		{"season_number", "INTEGER"},
		{"episode_number", "INTEGER"},
	} {
		if err := s.ensureColumn(ctx, "items", column.name, column.spec); err != nil {
			return fmt.Errorf("migrate TV hierarchy: %w", err)
		}
	}
	return nil
}
