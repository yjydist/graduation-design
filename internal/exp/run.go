package exp

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"grad/internal/lifecycle"
)

const (
	minPaperSamples         = 20
	DefaultSamples          = minPaperSamples
	DefaultRevocationRounds = 10
)

type Options struct {
	Suite            string
	Out              string
	Keep             bool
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

func Run(ctx context.Context, manager lifecycle.Manager, options Options) (runErr error) {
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
	out := options.Out
	if !filepath.IsAbs(out) {
		out = filepath.Join(manager.Root, out)
	}
	out, err := newRunDirectory(out)
	if err != nil {
		return err
	}
	if manager.Progress != nil {
		fmt.Fprintln(manager.Progress, "实验输出", out)
	}
	start := time.Now().UTC()
	manager.SecondBuyer = slices.Contains(names, "Exp-2") || slices.Contains(names, "Exp-3")
	instance, created, err := manager.Up(ctx, "", true, false)
	if created && !options.Keep {
		defer func() {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
			defer cancel()
			runErr = errors.Join(runErr, manager.DestroyCreated(cleanup, instance))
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
			suite, err = dynamic(ctx, app, out, options.RevocationRounds)
		case "Exp-4":
			var measurement *lifecycle.App
			measurement, err = manager.OpenMeasurement(ctx, instance)
			if err == nil {
				suite, err = performance(ctx, measurement, out, options.Samples)
				err = errors.Join(err, measurement.Close())
			}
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

// A failed or concurrent run can only write its own files.
func newRunDirectory(root string) (string, error) {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", err
	}
	return os.MkdirTemp(root, "run-")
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
