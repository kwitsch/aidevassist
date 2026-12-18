package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os/signal"
	"syscall"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/doctor"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/rpc"
)

const doctorUsage = "usage: aidevassist doctor [--socket <path>] [--json]"

// runDoctor checks the installation and exits 1 if any check fails.
func runDoctor(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("doctor", flag.ContinueOnError)
	flags.SetOutput(stderr)

	socket := flags.String("socket", "", "daemon socket (default: $AIDEVASSIST_SOCKET, else the systemd socket)")
	asJSON := flags.Bool("json", false, "print the report as JSON")

	if flags.Parse(args) != nil || flags.NArg() != 0 {
		fmt.Fprintln(stderr, doctorUsage)

		return exitUsage
	}

	rep, err := doctorReport(*socket)
	if err != nil {
		fmt.Fprintf(stderr, "aidevassist doctor: %v\n", err)

		return exitFailure
	}

	if *asJSON {
		err = json.NewEncoder(stdout).Encode(rep)
	} else {
		for _, c := range rep.Checks {
			if _, err = fmt.Fprintf(stdout, "%-5s %-13s %s\n", c.Status, c.Name, c.Detail); err != nil {
				break
			}
		}
	}

	if err != nil {
		fmt.Fprintf(stderr, "aidevassist doctor: %v\n", err)

		return exitFailure
	}

	if rep.Failed() {
		return exitFailure
	}

	return 0
}

func doctorReport(socket string) (doctor.Report, error) {
	var err error

	if socket == "" {
		if socket, err = rpc.DefaultSocket(); err != nil {
			return doctor.Report{}, err
		}
	}

	path, err := config.DefaultPath()
	if err != nil {
		return doctor.Report{}, err
	}

	cfg, err := config.Load(path)
	if err != nil {
		return doctor.Report{}, fmt.Errorf("configuration: %w (run `aidevassist config check`)", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	return doctor.Run(ctx, doctor.Options{Socket: socket, Config: cfg}), nil
}
