package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"grad/procurement/internal/node"
	"grad/procurement/seed"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	const usage = "usage: procurement-node <seed|prepare|serve|issue-actor-token> [flags]"
	if len(args) == 0 {
		return errors.New(usage)
	}
	if args[0] == "--help" || args[0] == "-h" {
		fmt.Println(usage)
		return nil
	}
	command := flag.NewFlagSet(args[0], flag.ContinueOnError)
	switch args[0] {
	case "seed":
		dir := command.String("dir", os.Getenv("FABRIC_INSTANCE"), "Fabric instance directory")
		timeout := command.Duration("timeout", 3*time.Minute, "seed deadline")
		if err := command.Parse(args[1:]); err != nil {
			return err
		}
		if *dir == "" || command.NArg() != 0 {
			return errors.New("seed requires --dir or FABRIC_INSTANCE")
		}
		ctx, cancel := context.WithTimeout(ctx, *timeout)
		defer cancel()
		inst, err := seed.OpenInstance(*dir)
		if err != nil {
			return err
		}
		deploy, err := inst.LoadDeployment()
		if err != nil {
			return err
		}
		db, err := inst.Database(ctx)
		if err != nil {
			return err
		}
		defer db.Close()
		_, err = seed.Seed(ctx, inst, db, deploy)
		return err
	case "prepare":
		fabricDir := command.String("fabric", os.Getenv("FABRIC_INSTANCE"), "seeded Fabric instance directory")
		output := command.String("output", "", "new per-domain mount directory")
		if err := command.Parse(args[1:]); err != nil {
			return err
		}
		if *fabricDir == "" || *output == "" || command.NArg() != 0 {
			return errors.New("prepare requires --fabric and --output")
		}
		return seed.PrepareWorkbench(ctx, *fabricDir, *output)
	case "serve":
		config := command.String("config", "", "local domain configuration file")
		if err := command.Parse(args[1:]); err != nil {
			return err
		}
		if *config == "" || command.NArg() != 0 {
			return errors.New("serve requires --config")
		}
		return node.Serve(ctx, *config)
	case "issue-actor-token":
		config := command.String("config", "", "local domain configuration file")
		subject := command.String("subject", "", "local agent DID")
		out := command.String("out", "", "private bearer output file")
		if err := command.Parse(args[1:]); err != nil {
			return err
		}
		if *config == "" || *subject == "" || *out == "" || command.NArg() != 0 {
			return errors.New("issue-actor-token requires --config, --subject, and --out")
		}
		return node.IssueActorToken(ctx, *config, *subject, *out)
	default:
		return errors.New(usage)
	}
}
