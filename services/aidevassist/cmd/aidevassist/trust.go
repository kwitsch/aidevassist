package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/trust"
)

const trustUsage = "usage: aidevassist trust [<dir>] | --list | --revoke [<dir>]"

// openTTY opens the controlling terminal. Approving a project file needs a person at a terminal:
// an agent session has none, so it cannot approve a file for itself. Tests replace it.
var openTTY = func() (io.ReadWriteCloser, error) {
	return os.OpenFile("/dev/tty", os.O_RDWR, 0)
}

func runTrust(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("trust", flag.ContinueOnError)
	flags.SetOutput(stderr)

	list := flags.Bool("list", false, "list approved project files")
	revoke := flags.Bool("revoke", false, "withdraw the approval of the repository")

	if err := flags.Parse(args); err != nil || flags.NArg() > 1 || (*list && (*revoke || flags.NArg() > 0)) {
		fmt.Fprintln(stderr, trustUsage)

		return exitUsage
	}

	store, err := trustStore()
	if err != nil {
		return fail(stderr, "trust", err)
	}

	if *list {
		return trustList(store, stdout, stderr)
	}

	dir := "."
	if flags.NArg() == 1 {
		dir = flags.Arg(0)
	}

	eff, err := resolve(dir)
	if err != nil {
		return fail(stderr, "trust", err)
	}

	if *revoke {
		return trustRevoke(store, eff, stdout, stderr)
	}

	return trustGrant(store, eff, stdout, stderr)
}

func trustList(store *trust.Store, stdout, stderr io.Writer) int {
	entries, err := store.List()
	if err != nil {
		return fail(stderr, "trust", err)
	}

	dirs := make([]string, 0, len(entries))
	for dir := range entries {
		dirs = append(dirs, dir)
	}

	sort.Strings(dirs)

	for _, dir := range dirs {
		e := entries[dir]
		fmt.Fprintf(stdout, "%s\t%s\t%s\t%s\n", dir, e.SHA256, e.Time.UTC().Format(time.RFC3339), strings.Join(e.Keys, ","))
	}

	return 0
}

func trustRevoke(store *trust.Store, eff *api.EffectiveConfig, stdout, stderr io.Writer) int {
	found, err := store.Revoke(eff.CommonDir)
	if err != nil {
		return fail(stderr, "trust", err)
	}

	if !found {
		fmt.Fprintf(stdout, "No approval for %s.\n", eff.Home)

		return 0
	}

	fmt.Fprintf(stdout, "Approval for %s withdrawn.\n", eff.Home)

	return 0
}

func trustGrant(store *trust.Store, eff *api.EffectiveConfig, stdout, stderr io.Writer) int {
	if eff.File == "" {
		fmt.Fprintf(stderr, "aidevassist trust: %s has no project file\n", eff.Home)

		return exitFailure
	}

	var loosened []api.ConfigEntry

	for _, e := range eff.Entries {
		if e.Source == api.SourceProjectUntrusted {
			loosened = append(loosened, e)
		}
	}

	if len(loosened) == 0 {
		fmt.Fprintf(stdout, "%s needs no approval: it does not send data anywhere new, or is already approved.\n", eff.File)

		return 0
	}

	fmt.Fprintf(stdout, "Project file: %s\nSHA-256:      %s\n\nIt asks to send data outside this machine and Claude:\n", eff.File, eff.FileSHA256)

	keys := make([]string, 0, len(loosened))

	for _, e := range loosened {
		keys = append(keys, e.Key)
		fmt.Fprintf(stdout, "  %s = %s   (daemon: %s)\n", e.Key, config.Format(e.Requested), config.Format(e.Value))
	}

	if llm, ok := eff.Entry("llm.url"); ok {
		fmt.Fprintf(stdout, "\nTarget endpoint (llm.url): %s\n", config.Format(llm.Value))
	}

	tty, err := openTTY()
	if err != nil {
		fmt.Fprintf(stderr, "aidevassist trust: approval needs a terminal: %v\n", err)

		return exitFailure
	}
	defer tty.Close()

	fmt.Fprint(tty, "\nApprove this file? Any later change to it withdraws the approval. [y/N] ")

	answer, err := bufio.NewReader(tty).ReadString('\n')
	if err != nil && answer == "" {
		return fail(stderr, "trust", fmt.Errorf("read the answer: %w", err))
	}

	if answer = strings.ToLower(strings.TrimSpace(answer)); answer != "y" && answer != "yes" {
		fmt.Fprintln(stdout, "Not approved.")

		return exitFailure
	}

	if err := store.Grant(eff.CommonDir, trust.Entry{SHA256: eff.FileSHA256, Time: time.Now().UTC(), Keys: keys}); err != nil {
		return fail(stderr, "trust", err)
	}

	fmt.Fprintf(stdout, "Approved for %s.\n", eff.Home)

	return 0
}
