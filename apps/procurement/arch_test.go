package procurement_test

import (
	"os/exec"
	"testing"
)

// TestModuleArchitecture applies the repository architecture rules to this module.
func TestModuleArchitecture(t *testing.T) {
	command := exec.Command("python3", "../../infra/check_go_dependencies.py", "procurement")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("architecture check: %v\n%s", err, output)
	}
}
