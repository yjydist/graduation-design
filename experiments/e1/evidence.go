package e1

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"grad/experiments/harness"
	"grad/platform/core/ledger/fabric"
)

func writePublicJSON(path string, value any) error {
	b, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return writePublicFile(path, append(b, '\n'))
}

func writePublicFile(path string, b []byte) error {
	if bytes.Contains(b, []byte("-----BEGIN ")) && bytes.Contains(b, []byte("PRIVATE KEY-----")) {
		return fmt.Errorf("private key in evidence file %s", filepath.Base(path))
	}
	return harness.WriteAtomic(path, b, 0o644)
}

func (e *e1Trial) finish() (err error) {
	if e.didServer != nil {
		err = errors.Join(err, e.didServer.Close())
	}
	err = errors.Join(err, e.writeHTTP(), e.save("llm-traces", e.traces))
	if e.database == nil {
		return err
	}
	defer e.database.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if e.stateProvider != nil {
		err = errors.Join(err, e.exportBlocks(ctx))
	}
	if e.gatewayService != nil {
		observation, readErr := e.gatewayService.Observations().ReadTask(ctx, "")
		if readErr != nil {
			err = errors.Join(err, fmt.Errorf("read committed gateway observations: %w", readErr))
		} else {
			err = errors.Join(err,
				e.save("db-quotes", observation.Quotes), e.save("db-orders", observation.Orders),
				e.save("db-decisions", observation.Decisions), e.save("db-challenges", observation.Challenges),
				e.save("db-business-keys", observation.BusinessKeys))
		}
	}
	return errors.Join(err, e.copyRunMaterials())
}

func (e *e1Trial) copyRunMaterials() error {
	if e.instance == nil {
		return nil
	}
	top := filepath.Join(e.config.OutputDir, "materials")
	for _, name := range []string{"network.env", "genesis.pb", "configtx.yaml", "cryptogen.yaml", "orderer-a.json", "orderer-b.json", "orderer-c.json", "orderer-d.json"} {
		raw, err := os.ReadFile(filepath.Join(e.instance.Dir(), name))
		if err != nil {
			return err
		}
		if err := writePublicFile(filepath.Join(top, name), raw); err != nil {
			return err
		}
	}
	for _, name := range []string{"deployment.json", "approval.json", "bootstrap.json", "definition.json", "initialization.json", "fixtures.json", "context-manifest.json", "vc-v2.context.json"} {
		raw, err := os.ReadFile(e.instance.RegistryPath(name))
		if err != nil {
			return err
		}
		if err := writePublicFile(filepath.Join(top, "registry", name), raw); err != nil {
			return err
		}
	}
	for _, name := range []string{"did", "certifications", "grants", "ca"} {
		root := e.instance.RegistryPath(name)
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				return nil
			}
			if !entry.Type().IsRegular() {
				return fmt.Errorf("unexpected material: %s", entry.Name())
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			return writePublicFile(filepath.Join(top, "registry", name, rel), raw)
		})
		if err != nil {
			return err
		}
	}
	// Export only SHA-256 digests for SD-JWT credentials so full disclosures stay out of public evidence.
	credDigests := map[string]string{}
	credRoot := e.instance.RegistryPath("credentials")
	if err := filepath.WalkDir(credRoot, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel, err := filepath.Rel(credRoot, path)
		if err != nil {
			return err
		}
		sum, err := harness.SHA256File(path)
		if err != nil {
			return err
		}
		credDigests[filepath.ToSlash(rel)] = sum
		return nil
	}); err != nil {
		return err
	}
	return writePublicJSON(filepath.Join(top, "registry", "credentials-digests.json"), credDigests)
}

func (e *e1Trial) exportBlocks(ctx context.Context) (err error) {
	index, err := os.Create(filepath.Join(e.config.OutputDir, "blocks.jsonl"))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, index.Close()) }()
	enc := json.NewEncoder(index)
	view := fabric.View{DB: e.database, Deployment: e.fabricDeployment}
	for applied, err := range view.ListAppliedBlocks(ctx, 0) {
		if err != nil {
			return err
		}
		block := applied.Block
		txs, err := blockTransactions(block)
		if err != nil {
			return fmt.Errorf("block %d transactions: %w", block.Number, err)
		}
		path := fmt.Sprintf("blocks/%06d.pb", block.Number)
		if err := writePublicFile(filepath.Join(e.config.OutputDir, path), applied.Raw); err != nil {
			return err
		}
		if err := enc.Encode(blockEvidence{Point: block.Point, ParentHash: block.Parent, Raw: path, Transactions: txs}); err != nil {
			return err
		}
	}
	return nil
}

type blockTransactionEvidence struct {
	Index          int      `json:"index"`
	TxID           string   `json:"txId"`
	ValidationCode string   `json:"validationCode"`
	WriteKeys      []string `json:"writeKeys"`
}

func blockTransactions(block *fabric.Block) ([]blockTransactionEvidence, error) {
	var transactions []blockTransactionEvidence
	for _, tx := range block.Transactions {
		if tx.ID == "" {
			continue
		}
		writes, err := tx.ProposedRegistryWrites()
		if err != nil {
			return nil, err
		}
		var keys []string
		for _, write := range writes {
			keys = append(keys, write.Key)
		}
		transactions = append(transactions, blockTransactionEvidence{
			Index: tx.Index, TxID: tx.ID, ValidationCode: tx.ValidationCode, WriteKeys: keys,
		})
	}
	return transactions, nil
}
