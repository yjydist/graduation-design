package harness

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jszwec/csvutil"
)

// RunIdentity identifies the source checkout used for a formal run.
type RunIdentity struct {
	RunID        string `json:"runId"`
	SourceCommit string `json:"sourceCommit"`
}

// MissingItem records a planned observation that could not be made.
type MissingItem struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Reason string `json:"reason"`
}

// RunConclusion reports the formal lifecycle's terminal status.
type RunConclusion struct {
	RunID        string                `json:"runId"`
	Status       string                `json:"status"`
	Stage        string                `json:"stage"`
	Diagnostic   string                `json:"diagnostic,omitempty"`
	MissingItems []MissingItem         `json:"missingItems,omitempty"`
	SecretScan   *SecretScanConclusion `json:"secretScan,omitempty"`
}

type SecretScanConclusion struct {
	Passed   bool `json:"passed"`
	Files    int  `json:"files"`
	Findings int  `json:"findings"`
}

// AnalysisInputs tracks the exact bytes read by an offline analysis.
type AnalysisInputs struct {
	dir     string
	Hashes  map[string]string
	Missing []string
}

// OpenAnalysis accepts a destination outside the source directory and creates
// it for derived artifacts. Missing source records can still be reported.
func OpenAnalysis(runDir, outDir string) (*AnalysisInputs, string, error) {
	absRun, err := analysisPath(runDir)
	if err != nil {
		return nil, "", err
	}
	absOut, err := analysisPath(outDir)
	if err != nil {
		return nil, "", err
	}
	relative, err := filepath.Rel(absRun, absOut)
	if err != nil {
		return nil, "", err
	}
	if relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return nil, "", fmt.Errorf("derived output directory %q must be outside raw run directory %q", absOut, absRun)
	}
	if err := os.MkdirAll(absOut, 0o755); err != nil {
		return nil, "", err
	}
	return &AnalysisInputs{dir: absRun, Hashes: map[string]string{}}, absOut, nil
}

// SourceTable renders links to the inputs that were read, relative to the
// resolved output directory from OpenAnalysis, with their SHA-256 digests.
func (inputs *AnalysisInputs) SourceTable(outDir string) (string, error) {
	relative, err := filepath.Rel(outDir, inputs.dir)
	if err != nil {
		return "", fmt.Errorf("link analysis inputs: %w", err)
	}
	var table strings.Builder
	table.WriteString("\n## 原始输入文件摘要 (SHA-256)\n\n")
	table.WriteString("| 原始文件 | SHA-256 |\n| --- | --- |\n")
	for _, name := range slices.Sorted(maps.Keys(inputs.Hashes)) {
		link := url.URL{Path: filepath.ToSlash(filepath.Join(relative, name))}
		fmt.Fprintf(&table, "| [`%s`](<%s>) | `%s` |\n", name, link.String(), inputs.Hashes[name])
	}
	return table.String(), nil
}

func analysisPath(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if !errors.Is(err, os.ErrNotExist) {
		return resolved, err
	}
	parent := filepath.Dir(absolute)
	resolved, err = analysisPath(parent)
	if err != nil {
		return "", err
	}
	return filepath.Join(resolved, filepath.Base(absolute)), nil
}

// Read treats an absent file as a missing observation. Other I/O errors fail the analysis.
func (inputs *AnalysisInputs) Read(name string) ([]byte, error) {
	raw, err := os.ReadFile(filepath.Join(inputs.dir, name))
	if errors.Is(err, os.ErrNotExist) {
		inputs.Missing = append(inputs.Missing, name)
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read analysis input %s: %w", name, err)
	}
	inputs.Hashes[name] = SHA256Bytes(raw)
	return raw, nil
}

// JSON decodes an optional recorded input. Invalid JSON fails with its filename.
func (inputs *AnalysisInputs) JSON(name string, destination any) (bool, error) {
	raw, err := inputs.Read(name)
	if err != nil || raw == nil {
		return false, err
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return false, fmt.Errorf("decode %s: expected records, got null", name)
	}
	if err := json.Unmarshal(raw, destination); err != nil {
		return false, fmt.Errorf("decode %s: %w", name, err)
	}
	return true, nil
}

// ReadAnalysisCSV reads the same bytes used for the analysis input checksum.
func ReadAnalysisCSV[T any](inputs *AnalysisInputs, name string) ([]T, error) {
	raw, err := inputs.Read(name)
	if err != nil || raw == nil {
		return nil, err
	}
	reader, err := csvutil.NewDecoder(csv.NewReader(bytes.NewReader(raw)))
	if err != nil {
		return nil, fmt.Errorf("decode %s header: %w", name, err)
	}
	header, err := csvutil.Header(new(T), "csv")
	if err != nil {
		return nil, fmt.Errorf("build %s schema: %w", name, err)
	}
	if !slices.Equal(reader.Header(), header) {
		return nil, fmt.Errorf("decode %s: header differs from recorded schema", name)
	}
	var rows []T
	for {
		var row T
		err := reader.Decode(&row)
		if errors.Is(err, io.EOF) {
			return rows, nil
		}
		if err != nil {
			return nil, fmt.Errorf("decode %s row %d: %w", name, len(rows)+2, err)
		}
		rows = append(rows, row)
	}
}
