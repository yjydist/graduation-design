package seed

import (
	"context"

	"grad/framework/storage/fabric"
	"grad/framework/storage/fabric/provision"
)

const (
	// SubjectU is the default Domain A purchasing user DID in the three-domain procurement fixture.
	SubjectU  = "did:web:a.local:u"
	SubjectA1 = "did:web:a.local:a1"
	SubjectB1 = "did:web:b.local:b1"
	// SubjectC is the default Domain C supplier service DID in the three-domain procurement fixture.
	SubjectC = "did:web:c.local:supplier"
	// PurchasingAuthorityBRole binds the Domain B purchasing authority enrollment.
	PurchasingAuthorityBRole = "PA-B"
)

// fixtureRoles returns the named Fabric MSP role bindings used by the three-domain
// procurement fixture, workbench, and evaluation topology. Keeping this test/fixture
// role map in seed keeps core/ledger/fabric free of scenario-specific role tables.
func fixtureRoles() map[string]fabric.RoleSpec {
	return map[string]fabric.RoleSpec{
		"init":                   {Org: "a", User: "User1"},
		"T":                      {Org: "t", User: "User1"},
		"domainA":                {Org: "a", User: "User2"},
		"registrarA":             {Org: "a", User: "User3"},
		"IA":                     {Org: "a", User: "User4"},
		"U":                      {Org: "a", User: "User5"},
		"A1":                     {Org: "a", User: "User6"},
		"alt":                    {Org: "a", User: "User7"},
		"wrongA":                 {Org: "a", User: "User8"},
		"PA":                     {Org: "a", User: "User9"},
		"domainB":                {Org: "b", User: "User2"},
		"registrarB":             {Org: "b", User: "User3"},
		"IB":                     {Org: "b", User: "User4"},
		"B1":                     {Org: "b", User: "User5"},
		"U-in-B":                 {Org: "b", User: "User6"},
		PurchasingAuthorityBRole: {Org: "b", User: "User7"},
		"B2":                     {Org: "b", User: "User8"},
		"recoverB":               {Org: "b", User: "User9"},
		"domainC":                {Org: "c", User: "User2"},
		"registrarC":             {Org: "c", User: "User3"},
		"IC":                     {Org: "c", User: "User4"},
		"C":                      {Org: "c", User: "User5"},
		"probe1":                 {Org: "c", User: "User6"},
		"probe2":                 {Org: "c", User: "User7"},
		"read":                   {Org: "c", User: "User8"},
		"rogue":                  {Org: "x", User: "User1"},
		"adminA":                 {Org: "a", User: "Admin"},
		"adminB":                 {Org: "b", User: "Admin"},
		"adminC":                 {Org: "c", User: "Admin"},
	}
}

// OpenInstance opens a Fabric instance directory with the three-domain procurement role bindings.
func OpenInstance(dir string) (*fabric.Instance, error) {
	return fabric.OpenInstance(dir, fabric.WithRoles(fixtureRoles()), fabric.WithReadRole("c", "read"))
}

// defaultDeployOptions returns provision.DeployOptions configured for the three-domain procurement topology.
func defaultDeployOptions(retryInit bool) provision.DeployOptions {
	return provision.DeployOptions{
		RetryInit:     retryInit,
		Initializer:   "init",
		Root:          "T",
		TaskCreators:  []provision.TaskCreatorEnrollment{{Domain: "A", Subject: SubjectU, Role: "U"}},
		ResourceOwner: SubjectC,
		ResourceRole:  "C",
		ProbeOneRole:  "probe1",
		ProbeTwoRole:  "probe2",
	}
}

// DeployInstance provisions, approves, commits, and initializes the Fabric registry chaincode
// on inst using the default three-domain procurement deployment options.
func DeployInstance(ctx context.Context, inst *fabric.Instance, retryInit bool) (*fabric.Deployment, error) {
	return provision.Deploy(ctx, inst, defaultDeployOptions(retryInit))
}
