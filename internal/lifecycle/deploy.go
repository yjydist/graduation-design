package lifecycle

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"grad/internal/fabric"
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

func (m Manager) stageRegistry(i Instance, pkg []byte) error {
	dir := filepath.Join(m.Dir(i.Name), "registry")
	built, err := os.ReadFile(filepath.Join(m.Root, "build", "authregistry"))
	if err != nil {
		return err
	}
	if err = os.Mkdir(dir, 0700); err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(dir, "authregistry"), built, 0755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "chaincode.tar.gz"), pkg, 0600)
}

func (m Manager) prepareChaincode(ctx context.Context, i Instance) error {
	// Compose's --wait-timeout only starts after the daemon responds.
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	dir := m.Dir(i.Name)
	m.say("[" + i.Name + "] 启动 3 Peer 和 4 SmartBFT Orderer")
	if _, err := m.fabric(ctx, i, "up"); err != nil {
		return fmt.Errorf("Fabric 组网失败, 请检查 Docker 服务和镜像下载: %w", err)
	}
	start := []string{"compose", "--profile", "registry", "up", "-d", "--wait", "--wait-timeout", "30"}
	if _, err := m.fabric(ctx, i, append(start, "chaincode")...); err != nil {
		return err
	}
	m.say("[" + i.Name + "] 安装并提交共享 CCaaS")
	orderer := []string{"-o", "127.0.0.1:" + strconv.Itoa(i.FabricBase+3), "--tls", "--cafile",
		filepath.Join(dir, "crypto", "ordererOrganizations", "oa.local", "orderers", "orderer-a.oa.local", "tls", "ca.crt"),
		"--ordererTLSHostnameOverride", "orderer-a", "--connTimeout", "4s"}
	definition := []string{"-C", fabric.Channel, "-n", fabric.Registry, "-v", "1.0", "--sequence", "1",
		"--signature-policy", "OutOf(2,'AMsp.peer','BMsp.peer','CMsp.peer')"}
	peer := func(org string, args ...string) ([]byte, error) {
		return m.fabric(ctx, i, append([]string{"peer", org, "Admin", "lifecycle", "chaincode"}, args...)...)
	}
	for _, org := range []string{"a", "b", "c"} {
		if _, err := peer(org, "install", filepath.Join(dir, "registry", "chaincode.tar.gz")); err != nil {
			return err
		}
		args := append([]string{"approveformyorg", "--package-id", i.packageID, "--waitForEventTimeout", "20s"}, definition...)
		if _, err := peer(org, append(args, orderer...)...); err != nil {
			return err
		}
	}
	args := append([]string{"commit", "--waitForEventTimeout", "25s"}, definition...)
	for offset, org := range []string{"a", "b", "c"} {
		args = append(args, "--peerAddresses", "127.0.0.1:"+strconv.Itoa(i.FabricBase+offset), "--tlsRootCertFiles", peerCA(dir, org))
	}
	_, err := peer("c", append(args, orderer...)...)
	return err
}
