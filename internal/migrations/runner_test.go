package migrations

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeMigrations builds a temporary directory holding one file per name.
func writeMigrations(t *testing.T, names ...string) string {
	t.Helper()

	dir := t.TempDir()
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("SELECT 1;\n"), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	return dir
}

func TestLoadSortsByVersionNotByDirectoryOrder(t *testing.T) {
	dir := writeMigrations(t,
		"0003_ledger_unique.sql",
		"0001_init.sql",
		"0002_add_invoice_lines.sql",
	)

	got, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d migrations, want 3", len(got))
	}

	for i, want := range []string{"0001", "0002", "0003"} {
		if got[i].VersionString() != want {
			t.Errorf("position %d = %s, want %s", i, got[i].VersionString(), want)
		}
	}
}

func TestLoadRejectsMalformedFilename(t *testing.T) {
	dir := writeMigrations(t, "0001_init.sql", "2_bad.sql")

	_, err := Load(dir)
	if err == nil {
		t.Fatal("Load accepted a malformed filename")
	}
	if !strings.Contains(err.Error(), "NNNN_lower_snake") {
		t.Errorf("error does not explain the convention: %v", err)
	}
}

func TestLoadRejectsVersionGap(t *testing.T) {
	dir := writeMigrations(t, "0001_init.sql", "0003_ledger_unique.sql")

	_, err := Load(dir)
	if err == nil {
		t.Fatal("Load accepted a gap in the sequence")
	}
	if !strings.Contains(err.Error(), "sequential") {
		t.Errorf("error does not mention the sequence: %v", err)
	}
}

func TestLoadIgnoresNonSQLFiles(t *testing.T) {
	dir := writeMigrations(t, "0001_init.sql")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("notes\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}

	got, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d migrations, want 1", len(got))
	}
}

func TestLoadRejectsEmptyDirectory(t *testing.T) {
	dir := t.TempDir()

	_, err := Load(dir)
	if err == nil {
		t.Fatal("Load accepted an empty directory")
	}
}

func TestWantsNoTransaction(t *testing.T) {
	cases := []struct {
		name string
		sql  string
		want bool
	}{
		{"directive first line", "-- migrate:no-transaction\nCREATE INDEX CONCURRENTLY i ON t (c);", true},
		{"trailing space", "-- migrate:no-transaction   \nSELECT 1;", true},
		{"no directive", "CREATE INDEX i ON t (c);", false},
		{"directive not first", "CREATE TABLE t (c int);\n-- migrate:no-transaction\n", false},
	}
	for _, c := range cases {
		if got := wantsNoTransaction(c.sql); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}
