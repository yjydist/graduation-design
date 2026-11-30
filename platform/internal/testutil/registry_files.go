package testutil

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// ScanDirForPrivateKeys walks dir and fails if any filename or file content contains private key material.
// Returns the sorted relative paths of all scanned non-directory files.
func ScanDirForPrivateKeys(dir string) ([]string, error) {
	var scanned []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		lower := strings.ToLower(filepath.ToSlash(rel))
		if strings.HasSuffix(lower, ".key") || strings.Contains(lower, ".key.") ||
			strings.Contains(lower, "keystore") || strings.Contains(lower, "private") {
			return fmt.Errorf("forbidden private key filename in public directory: %s", rel)
		}
		scanned = append(scanned, filepath.ToSlash(rel))
		if strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".pb") || lower == "registry" {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if bytes.Contains(data, []byte("PRIVATE KEY")) || bytes.Contains(data, []byte("EC PRIVATE KEY")) {
			return fmt.Errorf("forbidden PRIVATE KEY PEM content in public directory: %s", rel)
		}
		return nil
	})
	slices.Sort(scanned)
	return scanned, err
}

// CollectRegistryPublicFiles returns sorted relative paths of public registry artifacts under <instance>/registry.
// Any unexpected non-certificate file under registry/tls is rejected.
func CollectRegistryPublicFiles(regDir string) ([]string, error) {
	var out []string
	for _, sub := range []string{"ca", "tls", "did", "certifications", "credentials", "grants"} {
		root := filepath.Join(regDir, sub)
		if _, err := os.Stat(root); errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				return nil
			}
			rel, err := filepath.Rel(regDir, p)
			if err != nil {
				return err
			}
			if sub == "tls" && !strings.HasSuffix(d.Name(), ".cert.pem") {
				return fmt.Errorf("unexpected non-cert file %q in registry/tls", rel)
			}
			out = append(out, filepath.ToSlash(rel))
			return nil
		}); err != nil {
			return nil, err
		}
	}
	for _, single := range []string{
		"vc-v2.context.json",
		"context-manifest.json",
		"taskspec.json",
		"evidence-sample.json",
		"u-quote-sample.json",
		"fixtures.json",
		"seed.json",
	} {
		if _, err := os.Stat(filepath.Join(regDir, single)); err == nil {
			out = append(out, single)
		}
	}
	slices.Sort(out)
	return out, nil
}
