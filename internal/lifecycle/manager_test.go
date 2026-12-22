package lifecycle

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestExternalPortAndChaincodePackage(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	free, err := freeRange(t.Context(), port, 1)
	if err != nil || free == port {
		t.Fatalf("assigned port = %d %v", free, err)
	}
	id, _, err := chaincodePackage()
	if err != nil {
		t.Fatal(err)
	}
	repeated, _, err := chaincodePackage()
	if err != nil || id != repeated {
		t.Fatalf("non-deterministic package %s %s %v", id, repeated, err)
	}
}

func TestFreeRangeIncludesLastPort(t *testing.T) {
	for _, size := range []int{1, instanceFabricPorts} {
		start := 65536 - size
		// Do not require a well-known local port to be unused on this host.
		for p := start; p <= 65535; p++ {
			l, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(p))
			if err != nil {
				t.Skipf("port %d unavailable: %v", p, err)
			}
			l.Close()
		}
		if got, err := freeRange(t.Context(), start, size); err != nil || got != start {
			t.Fatalf("last range: %d %v", got, err)
		}
		if _, err := freeRange(t.Context(), start+1, size); err == nil {
			t.Fatal("accepted an occupied or out-of-bounds range")
		}
	}
}

func TestFailedSessionCleansUpAndReportsFailure(t *testing.T) {
	for _, fail := range []bool{false, true} {
		m := Manager{Root: t.TempDir()}
		bin := t.TempDir()
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		script := "#!/bin/sh\nexit 0\n"
		if fail {
			script = "#!/bin/sh\necho unavailable >&2\nexit 1\n"
		}
		putScript(t, filepath.Join(bin, "docker"), script)
		err := m.Run(t.Context(), false, false, func(context.Context, *App) error { t.Fatal("started without chaincode"); return nil })
		if err == nil || !errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), "unavailable") != fail {
			t.Fatalf("failure: %v", err)
		}
		dirs, _ := filepath.Glob(filepath.Join(m.Dir(""), "s-*"))
		if (len(dirs) > 0) != fail {
			t.Fatalf("cleanup: %v", dirs)
		}
	}
}
