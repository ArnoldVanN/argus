package postgres

import (
	"testing"

	"ariga.io/atlas/sql/migrate"
)

func TestAtlasSum(t *testing.T) {
	dir, err := migrate.NewLocalDir(".")
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate.Validate(dir); err != nil {
		t.Errorf("%v: run `go run ./cmd/migrate-hash` in apps/server", err)
	}
}
