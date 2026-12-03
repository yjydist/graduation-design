package domain

import (
	_ "embed"
	"maps"

	"grad/framework/delegation"
	"grad/framework/policy"
	"grad/protocol/registry"
)

//go:embed policy.rego
var applicationPolicy []byte

// PolicyBundle seals the procurement admission rules with optional registered
// mode plugins under the framework baseline.
func PolicyBundle(manifest policy.Manifest, root registry.RootRecord, modes *delegation.AuthModeRegistry) (map[string][]byte, string, error) {
	mapping, modules := modes.PolicyModules()
	manifest.ModeModules = maps.Clone(mapping)
	modules["procurement.rego"] = applicationPolicy
	return policy.BuildBundle(manifest, root, modules)
}
