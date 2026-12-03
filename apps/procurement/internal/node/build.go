package node

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	goruntime "runtime"

	"grad/procurement/api"
	"grad/protocol"
	"grad/protocol/registry"
)

type backendIdentity struct {
	DomainID     string `json:"domainId"`
	DeploymentID string `json:"deploymentId"`
	SHA256       string `json:"sha256"`
}

// executableSHA256 measures the running executable. On Linux the procfs
// handle still identifies the original executable after an on-disk replacement.
func executableSHA256() (string, error) {
	path := "/proc/self/exe"
	if goruntime.GOOS != "linux" {
		var err error
		path, err = os.Executable()
		if err != nil {
			return "", err
		}
	}
	executable, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer executable.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, executable); err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func (rt *runtime) buildIdentity(ctx context.Context) (api.BuildIdentity, error) {
	view := api.BuildIdentity{DeploymentID: rt.cfg.DeploymentID, Backends: map[string]string{
		rt.cfg.DomainID: rt.binarySHA256,
	}}
	for _, domain := range []string{"B", "C"} {
		peer, err := peerJSON[backendIdentity](ctx, rt, domain, "GET", "/internal/build-identity", nil)
		if err != nil {
			return api.BuildIdentity{}, err
		}
		if peer.DeploymentID != view.DeploymentID || peer.DomainID != domain || !protocol.IsHexDigest(peer.SHA256, false) {
			return api.BuildIdentity{}, registry.NewError(protocol.ErrCodeBindingMismatch, "backend identity does not match the deployment")
		}
		view.Backends[domain] = peer.SHA256
	}
	return view, nil
}
