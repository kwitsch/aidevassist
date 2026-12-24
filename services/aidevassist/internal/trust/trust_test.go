package trust

import (
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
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

// JSON null is a valid store without approvals, and it decodes to no map at all.
func TestAStoreThatHoldsNullIsEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "trust.json")
	if err := os.WriteFile(path, []byte("null\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	store := Open(path)

	if entries, err := store.List(); entries == nil || len(entries) != 0 || err != nil {
		t.Errorf("List = %v, %v; want an empty map", entries, err)
	}

	if found, err := store.Revoke("/repo/.git"); found || err != nil {
		t.Errorf("Revoke = %v, %v", found, err)
	}

	if err := store.Grant("/repo/.git", Entry{SHA256: "abc"}); err != nil {
		t.Fatalf("Grant: %v", err)
	}

	if ok, err := store.Trusted("/repo/.git", "abc"); !ok || err != nil {
		t.Errorf("Trusted = %v, %v", ok, err)
	}
}

// Every change reads the whole store and writes it back. Two changes at once must not each write
// what they read: one approval would be lost, or a revoked one would come back.
func TestConcurrentChangesLoseNothing(t *testing.T) {
	store := Open(filepath.Join(t.TempDir(), "state", "trust.json"))

	const n = 24

	dir := func(i int) string { return "/repo" + strconv.Itoa(i) + "/.git" }

	for i := range n {
		if err := store.Grant(dir(i), Entry{SHA256: "old"}); err != nil {
			t.Fatal(err)
		}
	}

	var wg sync.WaitGroup

	// The even ones are revoked while the odd ones are approved anew.
	for i := range n {
		wg.Go(func() {
			if i%2 == 0 {
				if found, err := store.Revoke(dir(i)); !found || err != nil {
					t.Errorf("Revoke(%d) = %v, %v", i, found, err)
				}

				return
			}

			if err := store.Grant(dir(i), Entry{SHA256: "new"}); err != nil {
				t.Errorf("Grant(%d): %v", i, err)
			}
		})
	}

	wg.Wait()

	entries, err := store.List()
	if err != nil {
		t.Fatal(err)
	}

	for i := range n {
		e, ok := entries[dir(i)]
		if want := i%2 == 1; ok != want || (want && e.SHA256 != "new") {
			t.Errorf("repository %d: %+v, approved = %v; want approved = %v with the new hash", i, e, ok, want)
		}
	}
}

// A change waits for the lock file beside the store, which another command holds while it changes
// the store.
func TestAChangeWaitsForTheLockOfTheStore(t *testing.T) {
	store := Open(filepath.Join(t.TempDir(), "trust.json"))

	if err := store.Grant("/repo/.git", Entry{SHA256: "abc"}); err != nil {
		t.Fatal(err)
	}

	lock, err := os.OpenFile(store.Path()+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 2)

	go func() {
		_, err := store.Revoke("/repo/.git")
		done <- err
	}()

	go func() { done <- store.Grant("/other/.git", Entry{SHA256: "abc"}) }()

	select {
	case err := <-done:
		t.Fatalf("a change went on under the lock of another one (%v)", err)
	case <-time.After(200 * time.Millisecond):
	}

	// Reading takes no lock: the store is replaced as a whole.
	if entries, err := store.List(); len(entries) != 1 || err != nil {
		t.Errorf("List under the lock = %v, %v; want the store untouched", entries, err)
	}

	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		if err := <-done; err != nil {
			t.Errorf("after the lock: %v", err)
		}
	}

	if entries, err := store.List(); len(entries) != 1 || entries["/other/.git"].SHA256 != "abc" || err != nil {
		t.Errorf("List = %v, %v; want the other repository alone", entries, err)
	}

	if info, err := os.Stat(store.Path() + ".lock"); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("lock file: %v, %v; want it kept with mode 600", info, err)
	}
}

func TestDefaultPathIsInTheStateDirectory(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", "/xdg/state")

	if got, err := DefaultPath(); err != nil || got != "/xdg/state/aidevassist/trust.json" {
		t.Errorf("DefaultPath() = %q, %v", got, err)
	}
}
