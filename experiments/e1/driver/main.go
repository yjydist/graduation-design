package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"grad/experiments/e1"
)

func main() {
	var cfg e1.Config
	flag.StringVar(&cfg.Revision, "revision", "", "fixed project commit")
	flag.StringVar(&cfg.OutputDir, "out", "", "experiment output directory")
	flag.StringVar(&cfg.LedgerctlPath, "ledgerctl", "", "ledgerctl binary built from the fixed commit")
	flag.StringVar(&cfg.InstanceDir, "dir", "", "isolated Fabric instance")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := e1.Run(ctx, cfg); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
