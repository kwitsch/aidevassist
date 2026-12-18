package trust

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestGrantTrustedRevoke(t *testing.T) {
	store := Open(filepath.Join(t.TempDir(), "state", "trust.json"))

	if ok, err := store.Trusted("/repo/.git", "abc"); ok || err != nil {
		t.Fatalf("empty store: trusted = %v, err = %v", ok, err)
	}

	if err := store.Grant("/repo/.git", Entry{SHA256: "abc", Time: time.Now(), Keys: []string{"loop.backend"}}); err != nil {
		t.Fatalf("Grant: %v", err)
	}

	info, err := os.Stat(store.Path())
	if err != nil {
		t.Fatal(err)
	}

	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("store mode = %o, want 600", perm)
	}

	for _, c := range []struct {
		dir, sha string
		want     bool
	}{
		{"/repo/.git", "abc", true},
		{"/repo/.git", "abd", false}, // the file changed
		{"/other/.git", "abc", false},
		{"/repo/.git", "", false},
	} {
		if ok, err := store.Trusted(c.dir, c.sha); ok != c.want || err != nil {
			t.Errorf("Trusted(%s, %q) = %v, %v; want %v", c.dir, c.sha, ok, err, c.want)
		}
	}

	if found, err := store.Revoke("/repo/.git"); !found || err != nil {
		t.Errorf("Revoke = %v, %v", found, err)
	}

	if found, err := store.Revoke("/repo/.git"); found || err != nil {
		t.Errorf("second Revoke = %v, %v", found, err)
	}

	if ok, _ := store.Trusted("/repo/.git", "abc"); ok {
		t.Error("still trusted after Revoke")
	}
}

func TestCorruptStoreIsAnError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "trust.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	if ok, err := Open(path).Trusted("/repo/.git", "abc"); ok || err == nil {
		t.Errorf("Trusted on a corrupt store = %v, %v; want false and an error", ok, err)
	}
}

func TestDefaultPathIsInTheStateDirectory(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", "/xdg/state")

	if got, err := DefaultPath(); err != nil || got != "/xdg/state/aidevassist/trust.json" {
		t.Errorf("DefaultPath() = %q, %v", got, err)
	}
}
