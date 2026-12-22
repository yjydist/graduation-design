package exp

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"grad/internal/lifecycle"
	"grad/internal/workspace"
)

const (
	minPaperSamples         = 20
	DefaultSamples          = minPaperSamples
	DefaultRevocationRounds = 10
)

type Options struct {
	Suite            string
	Endpoint         string
	Model            string
	Samples          int
	RevocationRounds int
}

type suiteReport struct {
	Name         string   `json:"name"`
	Rows         int      `json:"rows"`
	Files        []string `json:"files"`
	SamplingMode string   `json:"samplingMode,omitempty"`
}

type summary struct {
	Instance  string        `json:"instance"`
	Channel   string        `json:"channel"`
	StartedAt time.Time     `json:"startedAt"`
	Suites    []suiteReport `json:"suites"`
}

func Run(ctx context.Context, manager lifecycle.Manager, options Options) error {
	return options.run(ctx, manager, workspace.Root(manager.Root), manager.Progress)
}

type batchRuntime interface {
	Run(context.Context, bool, bool, func(context.Context, *lifecycle.App) error) error
}

func (options Options) run(ctx context.Context, manager batchRuntime, root workspace.Root, progress io.Writer) error {
	if (options.Endpoint == "") != (options.Model == "") {
		return errors.New("--openai-endpoint and --model must be used together")
	}
	if options.Endpoint != "" && options.Suite != "all" && options.Suite != "Exp-1" {
		return errors.New("--model only applies to Exp-1 or all")
	}
	if options.Samples < 1 {
		return errors.New("--samples must be at least 1")
	}
	if options.RevocationRounds < 1 {
		return errors.New("--revocation-rounds must be at least 1")
	}
	names := []string{"Exp-1", "Exp-2", "Exp-3", "Exp-4"}
	if options.Suite != "all" {
		if !slices.Contains(names, options.Suite) {
			return fmt.Errorf("unknown experiment %q", options.Suite)
		}
		names = []string{options.Suite}
	}
	out, err := root.NewRunDirectory()
	if err != nil {
		return err
	}
	if progress != nil {
		fmt.Fprintln(progress, "实验输出", out)
	}
	start := time.Now().UTC()
	secondBuyer := slices.Contains(names, "Exp-2") || slices.Contains(names, "Exp-3")
	return manager.Run(ctx, false, secondBuyer, func(ctx context.Context, app *lifecycle.App) error {
		record := summary{Instance: app.Instance.Name, Channel: app.Instance.Channel, StartedAt: start}
		for _, name := range names {
			if err := ctx.Err(); err != nil {
				return err
			}
			if progress != nil {
				fmt.Fprintln(progress, name, record.Instance)
			}
			suite, err := options.runSuite(ctx, app, name, out)
			if err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			record.Suites = append(record.Suites, suite)
			if err := writeSummary(out, record); err != nil {
				return err
			}
		}
		return nil
	})
}

func (options Options) runSuite(ctx context.Context, app *lifecycle.App, name, out string) (suiteReport, error) {
	switch name {
	case "Exp-1":
		return functional(ctx, app, out, options)
	case "Exp-2":
		return security(ctx, app, out)
	case "Exp-3":
		return dynamic(ctx, app, out, options.RevocationRounds)
	case "Exp-4":
		measurement, err := app.OpenMeasurement(ctx)
		if err != nil {
			return suiteReport{}, err
		}
		report, err := performance(ctx, measurement, out, options.Samples)
		return report, errors.Join(err, measurement.Close())
	}
	return suiteReport{}, fmt.Errorf("unknown experiment %q", name)
}

func writeSummary(out string, record summary) error {
	raw, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(out, ".summary-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(append(raw, '\n'))
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(out, "summary.json"))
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

// stats uses nearest-rank percentiles. It sorts the measurements in place.
func stats(values []float64) (mean, p50, p95 float64) {
	if len(values) == 0 {
		return 0, 0, 0
	}
	slices.Sort(values)
	for _, value := range values {
		mean += value
	}
	count := float64(len(values))
	return mean / count, values[int(math.Ceil(count*0.50))-1], values[int(math.Ceil(count*0.95))-1]
}

func format(value float64) string { return strconv.FormatFloat(value, 'f', 3, 64) }
