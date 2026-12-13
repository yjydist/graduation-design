package lifecycle

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"grad/internal/protocol"
)

const packageLabel = "authregistry_native"

type packageFile struct {
	name    string
	content []byte
}

func archive(files ...packageFile) ([]byte, error) {
	var raw bytes.Buffer
	zip := gzip.NewWriter(&raw)
	writer := tar.NewWriter(zip)
	for _, file := range files {
		if err := writer.WriteHeader(&tar.Header{Name: file.name, Mode: 0o644, Size: int64(len(file.content))}); err != nil {
			return nil, err
		}
		if _, err := writer.Write(file.content); err != nil {
			return nil, err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	if err := zip.Close(); err != nil {
		return nil, err
	}
	return raw.Bytes(), nil
}

func chaincodePackage() (string, []byte, error) {
	connection := []byte(`{"address":"chaincode:9999","dial_timeout":"5s","tls_required":false}`)
	code, err := archive(packageFile{"connection.json", connection})
	if err != nil {
		return "", nil, err
	}
	metadata := []byte(`{"type":"ccaas","label":"` + packageLabel + `"}`)
	pkg, err := archive(packageFile{"metadata.json", metadata}, packageFile{"code.tar.gz", code})
	if err != nil {
		return "", nil, err
	}
	return packageLabel + ":" + protocol.DigestBytes(pkg), pkg, nil
}

// stageChaincodeBinary guards against running a newer host binary with an older contract.
func (m Manager) stageChaincodeBinary(i Instance, upgrade bool) error {
	dir := filepath.Join(m.Dir(i.Name), "registry")
	built, err := os.ReadFile(filepath.Join(m.Root, "build", "authregistry"))
	if err != nil {
		return fmt.Errorf("build/authregistry: %w", err)
	}
	bin := filepath.Join(dir, "authregistry")
	deployed, err := os.ReadFile(bin)
	switch {
	case err == nil && bytes.Equal(built, deployed):
		return nil
	case err == nil && !upgrade:
		return fmt.Errorf("chaincode differs for %s, stop it with grad down --name %s and run grad up --name %s --upgrade-chaincode", i.Name, i.Name, i.Name)
	case err != nil && !os.IsNotExist(err):
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return writeFile(bin, built, 0o755)
}

func (m Manager) prepareChaincode(ctx context.Context, i Instance, app *App, recreate bool) error {
	dir := filepath.Join(m.Dir(i.Name), "registry")
	if err := writeJSON(filepath.Join(dir, "root.json"), app.Root); err != nil {
		return err
	}
	packageID, pkg, err := chaincodePackage()
	if err != nil {
		return err
	}
	archivePath := filepath.Join(dir, "chaincode.tar.gz")
	if err := writeFile(archivePath, pkg, 0o600); err != nil {
		return err
	}
	if err := writeFile(filepath.Join(dir, "package.id"), []byte(packageID+"\n"), 0o600); err != nil {
		return err
	}
	if err := m.networkEnv(i, packageID); err != nil {
		return err
	}
	m.say("[" + i.Name + "] 启动 3 Peer 和 4 SmartBFT Orderer")
	if _, err := m.fabric(ctx, i, "up"); err != nil {
		return err
	}
	start := []string{"compose", "--profile", "registry", "up", "-d", "--wait", "--wait-timeout", "30"}
	if recreate {
		start = append(start, "--force-recreate")
	}
	if _, err := m.fabric(ctx, i, append(start, "chaincode")...); err != nil {
		return err
	}
	m.say("[" + i.Name + "] 安装并提交共享 CCaaS")
	orderer := []string{"-o", "127.0.0.1:" + strconv.Itoa(i.FabricBase+3), "--tls", "--cafile",
		filepath.Join(app.dir, "crypto", "ordererOrganizations", "oa.local", "orderers", "orderer-a.oa.local", "tls", "ca.crt"),
		"--ordererTLSHostnameOverride", "orderer-a", "--connTimeout", "4s"}
	definition := []string{"-C", protocol.Channel, "-n", protocol.Registry, "-v", "1.0", "--sequence", "1",
		"--signature-policy", "OutOf(2,'AMsp.peer','BMsp.peer','CMsp.peer')"}
	peer := func(org string, args ...string) ([]byte, error) {
		return m.fabric(ctx, i, append([]string{"peer", org, "Admin", "lifecycle", "chaincode"}, args...)...)
	}
	for _, org := range []string{"a", "b", "c"} {
		check := func() (bool, error) {
			raw, err := peer(org, "queryinstalled", "--output", "json")
			if err != nil {
				return false, err
			}
			return bytes.Contains(raw, []byte(packageID)), nil
		}
		installed, err := check()
		if err != nil {
			return err
		}
		if !installed {
			if _, err := peer(org, "install", archivePath); err != nil {
				return err
			}
			installed, err = check()
			if err != nil {
				return err
			}
			if !installed {
				return fmt.Errorf("peer %s did not install package %s", org, packageID)
			}
		}
		approved, err := peer(org, "queryapproved", "-C", protocol.Channel, "-n", protocol.Registry, "--sequence", "1", "--output", "json")
		if err == nil {
			if !bytes.Contains(approved, []byte(packageID)) {
				return fmt.Errorf("peer %s approved a different chaincode package", org)
			}
			continue
		}
		args := append([]string{"approveformyorg", "--package-id", packageID, "--waitForEventTimeout", "20s"}, definition...)
		if _, err := peer(org, append(args, orderer...)...); err != nil {
			return err
		}
	}
	committed, err := peer("c", "querycommitted", "-C", protocol.Channel, "-n", protocol.Registry, "--output", "json")
	if err == nil {
		var current struct {
			Sequence uint64 `json:"sequence"`
			Version  string `json:"version"`
		}
		if json.Unmarshal(committed, &current) != nil || current.Sequence != 1 || current.Version != "1.0" {
			return fmt.Errorf("unexpected committed chaincode definition")
		}
		return nil
	}
	args := append([]string{"commit", "--waitForEventTimeout", "25s"}, definition...)
	for offset, org := range []string{"a", "b", "c"} {
		args = append(args, "--peerAddresses", "127.0.0.1:"+strconv.Itoa(i.FabricBase+offset), "--tlsRootCertFiles", peerCA(app.dir, org))
	}
	_, err = peer("c", append(args, orderer...)...)
	return err
}
