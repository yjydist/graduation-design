package protocol

import (
	"slices"
	"strings"
)

// Constraint describes a closed interval for numeric claims, an enumerated
// set for string claims, or one exact value. Operators can be combined by name.
type Constraint struct {
	Max   *int64   `json:"max,omitempty"`
	Min   *int64   `json:"min,omitempty"`
	In    []string `json:"in,omitempty"`
	Equal *string  `json:"eq,omitempty"`
}

type Rights struct {
	Resources   []string              `json:"resources"`
	Actions     []string              `json:"actions"`
	Audiences   []string              `json:"audiences"`
	Constraints map[string]Constraint `json:"constraints,omitempty"`
}

func (r Rights) Valid() bool {
	for _, set := range [][]string{r.Resources, r.Actions, r.Audiences} {
		if !validSet(set) {
			return false
		}
	}
	for name, c := range r.Constraints {
		source, attribute, _ := strings.Cut(name, ".")
		if (source != "request" && source != "disclosed" && source != "business") || attribute == "" || !c.valid() {
			return false
		}
	}
	return true
}

func validSet(set []string) bool {
	seen := make(map[string]bool, len(set))
	for _, value := range set {
		if value == "" || strings.Contains(value, "*") || seen[value] {
			return false
		}
		seen[value] = true
	}
	return len(set) > 0
}

func (c Constraint) valid() bool {
	if c.Min != nil || c.Max != nil {
		return c.In == nil && c.Equal == nil && (c.Min == nil || c.Max == nil || *c.Min <= *c.Max)
	}
	if c.Equal != nil {
		return *c.Equal != "" && (c.In == nil || (validSet(c.In) && slices.Contains(c.In, *c.Equal)))
	}
	return validSet(c.In)
}

// Within permits additional constraints and requires every parent restriction
// to remain in force, including transitions from a set to a single exact value.
func (r Rights) Within(parent Rights) bool {
	if !r.Valid() || !parent.Valid() {
		return false
	}
	if !subset(r.Resources, parent.Resources) || !subset(r.Actions, parent.Actions) || !subset(r.Audiences, parent.Audiences) {
		return false
	}
	for name, p := range parent.Constraints {
		child, exists := r.Constraints[name]
		if !exists || !child.within(p) {
			return false
		}
	}
	return true
}

func subset(child, parent []string) bool {
	if len(child) > len(parent) {
		return false
	}
	if len(child) == 1 {
		return slices.Contains(parent, child[0])
	}
	members := make(map[string]bool, len(parent))
	for _, member := range parent {
		members[member] = true
	}
	for _, member := range child {
		if !members[member] {
			return false
		}
	}
	return true
}

func (c Constraint) within(p Constraint) bool {
	if p.Min != nil || p.Max != nil {
		return (c.Min != nil || c.Max != nil) && (p.Min == nil || c.Min != nil && *c.Min >= *p.Min) &&
			(p.Max == nil || c.Max != nil && *c.Max <= *p.Max)
	}
	if p.Equal != nil {
		return c.Equal != nil && *c.Equal == *p.Equal || len(c.In) == 1 && c.In[0] == *p.Equal
	}
	if c.Equal != nil {
		return slices.Contains(p.In, *c.Equal)
	}
	return len(c.In) > 0 && subset(c.In, p.In)
}

func (c Constraint) AllowsNumber(value int64) bool {
	return (c.Min != nil || c.Max != nil) &&
		(c.Min == nil || value >= *c.Min) && (c.Max == nil || value <= *c.Max)
}

func (c Constraint) AllowsString(value string) bool {
	return (c.In == nil || slices.Contains(c.In, value)) &&
		(c.Equal == nil || *c.Equal == value) && (c.Min == nil && c.Max == nil)
}

func (g GrantClaims) Validate() error {
	if g.ID == "" || g.Issuer == "" || g.Subject == "" || g.Issuer == g.Subject || g.IssuerCredential == "" || g.SubjectCredential == "" ||
		g.TaskID == "" || !ValidDigest(g.TaskDigest) || !g.Window.Valid() || !g.Rights.Valid() || g.Depth < 0 || g.Depth >= MaxDepth ||
		(g.ParentID == "" && g.ParentDigest != "") || (g.ParentID != "" && !ValidDigest(g.ParentDigest)) {
		return Reject(InvalidSchema, g.ID)
	}
	return nil
}

func (g GrantClaims) CheckParent(parent Grant) error {
	if g.ParentID != parent.ID || g.ParentDigest != parent.Digest ||
		g.Issuer != parent.Subject || g.IssuerCredential != parent.SubjectCredential ||
		g.TaskID != parent.TaskID || g.TaskDigest != parent.TaskDigest {
		return Reject(PathInvalid, g.ID)
	}
	if g.Depth >= parent.Depth || !g.Window.Within(parent.Window) || !g.Rights.Within(parent.Rights) {
		return Reject(DelegationExpansion, g.ID)
	}
	return nil
}
