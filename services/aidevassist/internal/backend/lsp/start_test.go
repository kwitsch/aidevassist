package lsp

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// The files are listed while the locate command runs, and what that prints becomes the program of the
// server: the listing must not read what is changed then. Only the race detector sees it.
func TestListingTheFilesReadsNoPartOfTheSpecThatChanges(t *testing.T) {
	dir := t.TempDir()

	locate := filepath.Join(dir, "locate")
	if err := os.WriteFile(locate, []byte("#!/bin/sh\necho "+filepath.Join(dir, "server")+"\n"), 0o755); err != nil { //nolint:gosec // a script of the test
		t.Fatal(err)
	}

	for range 40 {
		listed := make(chan struct{})

		// There is no server, so Start ends right behind the change.
		_, err := Start(context.Background(), Spec{Root: dir, Bin: locate, Serve: []string{}, Files: func(context.Context) ([]string, error) {
			close(listed)

			return nil, nil
		}})
		if err == nil {
			t.Fatal("a missing server was started")
		}

		<-listed
	}
}
