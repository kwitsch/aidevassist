package egress

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// TestNoGoFileOfTheModuleHasAFinding keeps work on this repository from being blocked by its own test
// values: put a value with the shape of a secret together from parts.
func TestNoGoFileOfTheModuleHasAFinding(t *testing.T) {
	if testing.Short() {
		t.Skip("scans every Go file of the module")
	}

	scan := mustScanner(t)

	var wg sync.WaitGroup

	err := filepath.WalkDir("../..", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || filepath.Ext(path) != ".go" {
			return err
		}

		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}

		// The scanner bounds the scans at the same time.
		wg.Go(func() {
			switch found, err := scan(context.Background(), string(raw)); {
			case err != nil:
				t.Errorf("%s: %v", path, err)
			case found:
				t.Errorf("%s has a finding (lines that have one alone: %v)", path, findingLines(scan, string(raw)))
			}
		})

		return nil
	})

	wg.Wait()

	if err != nil {
		t.Fatal(err)
	}
}

// findingLines are the numbers of the lines that are a finding without their neighbours.
func findingLines(scan ScanFunc, text string) []int {
	var out []int

	for i, line := range strings.Split(text, "\n") {
		if found, err := scan(context.Background(), line); err == nil && found {
			out = append(out, i+1)
		}
	}

	return out
}
