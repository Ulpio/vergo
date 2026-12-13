package db

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// The binary runs the embedded copy; db/migrations is the source. A file
// missing from the copy means a feature ships without its tables.
func TestEmbeddedMigrationsMatchSource(t *testing.T) {
	const source = "../../../db/migrations"
	files, err := filepath.Glob(filepath.Join(source, "*.up.sql"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no source migrations found: %v", err)
	}
	for _, f := range files {
		want, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		got, err := migrationsFS.ReadFile("migrations/" + filepath.Base(f))
		if err != nil {
			t.Errorf("%s is not embedded: run `make migrate-sync`", filepath.Base(f))
		} else if string(got) != string(want) {
			t.Errorf("%s differs from its source: run `make migrate-sync`", filepath.Base(f))
		}
	}
	embedded, err := fs.Glob(migrationsFS, "migrations/*.up.sql")
	if err != nil || len(embedded) != len(files) {
		t.Errorf("embedded %d migrations, source has %d (err %v)", len(embedded), len(files), err)
	}
}
