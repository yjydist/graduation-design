package lifecycle

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
	case err != nil && !os.IsNotExist(err):
		return err
	case err == nil && bytes.Equal(built, deployed):
		info, err := os.Stat(bin)
		if err != nil {
			return err
		}
		if info.Mode().Perm()&0o111 == 0o111 {
			return nil
		}
	}
	// After initial provisioning there is no trustworthy way to infer
	// the deployed version from a missing file.
	if !upgrade && (err == nil || !i.RootPending) {
		return fmt.Errorf("chaincode %s differs, is missing or lacks executable mode, stop it with grad down --name %s and run grad up --name %s --upgrade-chaincode", bin, i.Name, i.Name)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return writeFile(bin, built, 0o755)
}

// peer forwards Fabric 3.1.5's JSON representation of a Go protobuf.
// An empty list is encoded as {}. Reject unexpected keys or malformed
// entries so an inconclusive read never authorizes a deployment.
type peerEntry struct {
	Name      string `json:"name"`
	Sequence  int64  `json:"sequence"`
	Version   string `json:"version"`
	PackageID string `json:"package_id"`
	Source    struct {
		Type struct {
			LocalPackage struct {
				PackageID string `json:"package_id"`
			}
		}
	} `json:"source"`
}

func peerList(raw []byte, key string) ([]peerEntry, error) {
	var lists map[string][]peerEntry
	if err := json.Unmarshal(raw, &lists); err != nil {
		return nil, fmt.Errorf("read %s: %w", key, err)
	}
	rows := lists[key]
	if lists == nil || len(lists) != 0 && (len(lists) != 1 || rows == nil) {
		return nil, fmt.Errorf("unexpected %s response", key)
	}
	for _, row := range rows {
		if key == "installed_chaincodes" && row.PackageID == "" || key != "installed_chaincodes" && row.Name == "" {
			return nil, fmt.Errorf("invalid entry in %s", key)
		}
	}
	return rows, nil
}

func (m Manager) prepareChaincode(ctx context.Context, i Instance, app *App, recreate bool) error {
	dir := filepath.Join(m.Dir(i.Name), "registry")
	packageID, pkg, err := chaincodePackage()
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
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
		filepath.Join(app.dir(), "crypto", "ordererOrganizations", "oa.local", "orderers", "orderer-a.oa.local", "tls", "ca.crt"),
		"--ordererTLSHostnameOverride", "orderer-a", "--connTimeout", "4s"}
	definition := []string{"-C", protocol.Channel, "-n", protocol.Registry, "-v", "1.0", "--sequence", "1",
		"--signature-policy", "OutOf(2,'AMsp.peer','BMsp.peer','CMsp.peer')"}
	peer := func(org string, args ...string) ([]byte, error) {
		return m.fabric(ctx, i, append([]string{"peer", org, "Admin", "lifecycle", "chaincode"}, args...)...)
	}
	installed := func(org string) (bool, error) {
		raw, err := peer(org, "queryinstalled", "--output", "json")
		if err != nil {
			return false, err
		}
		rows, err := peerList(raw, "installed_chaincodes")
		return slices.ContainsFunc(rows, func(row peerEntry) bool { return row.PackageID == packageID }), err
	}
	defined := func(org, query, key string) (bool, error) {
		raw, err := peer(org, query, "-C", protocol.Channel, "--output", "json")
		if err != nil {
			return false, fmt.Errorf("peer %s %s: %w", org, query, err)
		}
		rows, err := peerList(raw, key)
		if err != nil {
			return false, err
		}
		found := false
		for _, row := range rows {
			if row.Name != protocol.Registry {
				continue
			}
			if found || row.Sequence != 1 || row.Version != "1.0" {
				return false, fmt.Errorf("peer %s %s: unexpected definition for %s", org, query, row.Name)
			}
			if query == "queryapproved" && row.Source.Type.LocalPackage.PackageID != packageID {
				return false, fmt.Errorf("peer %s approved a different chaincode package", org)
			}
			found = true
		}
		return found, nil
	}

	// Plan from successful list reads before making the first change.
	committed, err := defined("c", "querycommitted", "chaincode_definitions")
	if err != nil {
		return err
	}
	var install, approve []string
	for _, org := range []string{"a", "b", "c"} {
		if ok, err := installed(org); err != nil {
			return err
		} else if !ok {
			install = append(install, org)
		}
		if ok, err := defined(org, "queryapproved", "approved_chaincode_definitions"); err != nil {
			return err
		} else if !ok {
			approve = append(approve, org)
		}
	}
	for _, org := range install {
		if _, err := peer(org, "install", archivePath); err != nil {
			return err
		}
		if ok, err := installed(org); err != nil {
			return err
		} else if !ok {
			return fmt.Errorf("peer %s did not install package %s", org, packageID)
		}
	}
	for _, org := range approve {
		args := append([]string{"approveformyorg", "--package-id", packageID, "--waitForEventTimeout", "20s"}, definition...)
		if _, err := peer(org, append(args, orderer...)...); err != nil {
			return err
		}
	}
	if committed {
		return nil
	}
	args := append([]string{"commit", "--waitForEventTimeout", "25s"}, definition...)
	for offset, org := range []string{"a", "b", "c"} {
		args = append(args, "--peerAddresses", "127.0.0.1:"+strconv.Itoa(i.FabricBase+offset), "--tlsRootCertFiles", peerCA(app.dir(), org))
	}
	_, err = peer("c", append(args, orderer...)...)
	return err
}
