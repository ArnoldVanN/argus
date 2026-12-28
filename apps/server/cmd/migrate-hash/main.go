// Dev-time tool: update atlas.sum after editing a generated migration.
//
//	go run ./cmd/migrate-hash
package main

import (
	"log"

	atlas "ariga.io/atlas/sql/migrate"
)

func main() {
	dir, err := atlas.NewLocalDir("migrations/postgres")
	if err != nil {
		log.Fatalf("open migrations dir: %v", err)
	}
	sum, err := dir.Checksum()
	if err != nil {
		log.Fatalf("hash migrations: %v", err)
	}
	if err := atlas.WriteSumFile(dir, sum); err != nil {
		log.Fatalf("write atlas.sum: %v", err)
	}
}
