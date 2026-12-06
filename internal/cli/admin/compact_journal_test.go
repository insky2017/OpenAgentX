package admincli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	openagentsqlite "openagentx/internal/persistence/sqlite"
)

func TestCompactJournalCLIRequiresExplicitConfirmationAndOfflineDatabase(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "journal.db")
	var out, stderr bytes.Buffer
	deps := Dependencies{Out: &out, Err: &stderr, ReadPassword: func(string) (string, error) { return "isolated test password", nil }}
	if code := ExecuteAdmin([]string{"compact-journal", "--db", path, "--vacuum"}, deps); code != 2 {
		t.Fatalf("vacuum without confirm=%d", code)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("invalid flags created database")
	}
	if code := ExecuteInit([]string{"--db", path}, deps); code != 0 {
		t.Fatalf("init=%d %s", code, stderr.String())
	}
	out.Reset()
	stderr.Reset()
	if code := ExecuteAdmin([]string{"compact-journal", "--db", path, "--json"}, deps); code != 0 {
		t.Fatalf("preview=%d %s", code, stderr.String())
	}
	var result openagentsqlite.JournalCompactionResult
	if err := json.Unmarshal(out.Bytes(), &result); err != nil || !result.Preview || result.DeletedEvents != 0 {
		t.Fatalf("preview result: %+v %v", result, err)
	}
	r, err := openagentsqlite.Open(context.Background(), path, openagentsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if code := ExecuteAdmin([]string{"compact-journal", "--db", path, "--confirm"}, deps); code != 1 {
		t.Fatalf("online maintenance=%d", code)
	}
	r.Close()
	out.Reset()
	stderr.Reset()
	if code := ExecuteAdmin([]string{"compact-journal", "--db", path, "--confirm", "--vacuum", "--json"}, deps); code != 0 {
		t.Fatalf("confirmed=%d %s", code, stderr.String())
	}
	if err = json.Unmarshal(out.Bytes(), &result); err != nil || result.Preview || !result.Vacuumed {
		t.Fatalf("confirmed result %+v %v", result, err)
	}
}
