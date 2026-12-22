// Package lifecycle assembles one isolated Fabric session and its domain services.
package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"

	"grad/internal/demoagent"
	"grad/internal/fabric"
	"grad/internal/procurement"
	"grad/internal/protocol"
	"grad/internal/workspace"
)

type Instance struct {
	Name, Workspace, Allocation, Channel string
	Roster                               procurement.Roster
	FabricBase, HTTPBase                 int
	Demo                                 bool
	packageID                            string
}

const (
	instanceHTTPPorts   = 5
	instanceFabricPorts = 8
)

// Ports lists the protocol domains and doubles as the local DID allowlist.
func (i Instance) Ports() map[string]int {
	return map[string]int{"T": i.HTTPBase, "A": i.HTTPBase + 1, "B": i.HTTPBase + 2, "C": i.HTTPBase + 3}
}

// ConsolePort is reserved separately from the protocol domain ports.
func (i Instance) ConsolePort() int { return i.HTTPBase + instanceHTTPPorts - 1 }

type Manager struct {
	Root     string
	Progress io.Writer
}

func (m Manager) home() workspace.Root   { return workspace.Root(m.Root) }
func (m Manager) Dir(name string) string { return m.home().Dir(name) }

// Run owns the session from the first deployment write through the last
// cleanup attempt. Never reopen wallets or attach to an existing network.
func (m Manager) Run(ctx context.Context, demo, secondBuyer bool, use func(context.Context, *App) error) (runErr error) {
	var model demoagent.Config
	if demo {
		var err error
		model, err = demoagent.Load(m.Root)
		if err != nil {
			return err
		}
	}
	session, err := m.home().Start(ctx)
	if err != nil {
		return err
	}
	defer func() { runErr = errors.Join(runErr, session.Close()) }()
	base, err := freeRange(ctx, 17200, instanceFabricPorts+instanceHTTPPorts)
	if err != nil {
		return err
	}
	i := Instance{Name: session.Name, Workspace: m.home().ID(), Allocation: session.Allocation,
		Channel: fabric.Channel, FabricBase: base, HTTPBase: base + instanceFabricPorts, Demo: demo, Roster: procurement.SingleBuyer}
	if secondBuyer {
		i.Roster = procurement.TwoBuyers
	}
	m.say("[" + i.Name + "] 准备 Fabric 身份与通道")
	pkgID, pkg, err := chaincodePackage()
	if err != nil {
		return err
	}
	i.packageID = pkgID
	if err = m.stageRegistry(i, pkg); err != nil {
		return err
	}
	if _, err = m.home().Run(ctx, "sh", []string{"infra/fabric/tools.sh"}); err != nil {
		return err
	}
	if _, err = m.fabric(ctx, i, "init"); err != nil {
		return err
	}

	root, err := m.openDomain(ctx, i, "T")
	if err != nil {
		return err
	}
	defer func() { runErr = errors.Join(runErr, root.Close()) }()
	raw, err := protocol.MarshalCanonical(root.Root)
	if err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(root.dir(), "registry", "root.json"), raw, 0600); err != nil {
		return err
	}
	if err = m.prepareChaincode(ctx, i); err != nil {
		return err
	}
	m.say("[" + i.Name + "] 引导根信任与 A/B/C 钱包")
	return m.serve(ctx, i, root, model, use)
}

func freeRange(ctx context.Context, first, size int) (int, error) {
	for base := first; size > 0 && base <= 65536-size; base += size {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		listeners := make([]net.Listener, 0, size)
		for port := base; port < base+size; port++ {
			l, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(port))
			if err != nil {
				break
			}
			listeners = append(listeners, l)
		}
		for _, l := range listeners {
			l.Close()
		}
		if len(listeners) == size {
			return base, nil
		}
	}
	return 0, errors.New("no available local port range")
}

func (m Manager) fabric(ctx context.Context, i Instance, args ...string) ([]byte, error) {
	env := []string{
		"GRAD_CHANNEL=" + fabric.Channel,
		"FABRIC_INSTANCE=" + m.Dir(i.Name),
		"COMPOSE_PROJECT_NAME=grad-" + i.Workspace + "-" + i.Name,
		"GRAD_INSTANCE=" + i.Name, "GRAD_WORKSPACE=" + i.Workspace,
		"GRAD_ALLOCATION=" + i.Allocation, "GRAD_PACKAGE_ID=" + i.packageID,
	}
	for offset, name := range []string{"PEER_A", "PEER_B", "PEER_C", "ORDERER_A", "ADMIN_A", "ADMIN_B", "ADMIN_C", "ADMIN_D"} {
		env = append(env, "FABRIC_"+name+"="+strconv.Itoa(i.FabricBase+offset))
	}
	return m.home().Run(ctx, "sh", append([]string{"infra/fabric/network.sh"}, args...), env...)
}

func (m Manager) say(message string) {
	if m.Progress != nil {
		fmt.Fprintln(m.Progress, message)
	}
}
