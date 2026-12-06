package exp

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"grad/internal/lifecycle"
)

type Options struct {
	Suite    string
	Out      string
	Keep     bool
	Endpoint string
	Model    string
}

type suiteReport struct {
	Name  string   `json:"name"`
	Rows  int      `json:"rows"`
	Files []string `json:"files"`
}

type summary struct {
	Instance  string        `json:"instance"`
	Channel   string        `json:"channel"`
	StartedAt time.Time     `json:"startedAt"`
	Suites    []suiteReport `json:"suites"`
}

func Run(ctx context.Context, manager lifecycle.Manager, options Options) (runErr error) {
	names := []string{"Exp-1", "Exp-2", "Exp-3", "Exp-4"}
	if options.Suite != "all" {
		if !slices.Contains(names, options.Suite) {
			return fmt.Errorf("unknown experiment %q", options.Suite)
		}
		names = []string{options.Suite}
	}
	out := options.Out
	if !filepath.IsAbs(out) {
		out = filepath.Join(manager.Root, out)
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	start := time.Now().UTC()
	instance, err := manager.Up(ctx, "", true)
	if instance.Name != "" && !options.Keep {
		defer func() {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
			defer cancel()
			runErr = errors.Join(runErr, manager.Destroy(cleanup, instance.Name))
		}()
	}
	if err != nil {
		return err
	}
	app, err := manager.Open(ctx, instance)
	if err != nil {
		return err
	}
	defer app.Close()
	record := summary{Instance: instance.Name, Channel: instance.Channel, StartedAt: start}
	for _, name := range names {
		if manager.Progress != nil {
			fmt.Fprintln(manager.Progress, name, instance.Name)
		}
		var suite suiteReport
		switch name {
		case "Exp-1":
			suite, err = functional(ctx, app, out, options)
		case "Exp-2":
			suite, err = security(ctx, app, out)
		case "Exp-3":
			suite, err = dynamic(ctx, app, manager.Dir(instance.Name), out)
		case "Exp-4":
			suite, err = performance(ctx, app, out)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		record.Suites = append(record.Suites, suite)
		if err := writeSummary(out, record); err != nil {
			return err
		}
	}
	return nil
}

func writeSummary(out string, record summary) error {
	raw, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(out, "summary.json"), append(raw, '\n'), 0o644)
}

func saveCSV(out, name string, rows [][]string) error {
	file, err := os.Create(filepath.Join(out, name))
	if err != nil {
		return err
	}
	writer := csv.NewWriter(file)
	err = writer.WriteAll(rows)
	return errors.Join(err, file.Close())
}
