package db

import (
	"context"
	"fmt"
	"slices"

	"github.com/ArnoldVanN/argus/apps/server/migrations/postgres"
)

// MigrateBefore applies the migrations that come before the file name.
func (d *DB) MigrateBefore(ctx context.Context, name string) error {
	files, err := listMigrations(postgres.FS)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(files, func(f migrationFile) bool { return f.name == name })
	if i < 0 {
		return fmt.Errorf("no migration %s", name)
	}
	return d.migrate(ctx, files[:i])
}
