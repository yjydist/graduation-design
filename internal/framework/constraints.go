package framework

import (
	"encoding/json"
	"strings"

	"grad/internal/protocol"
)

// CheckConstraints looks up each signed attribute exclusively in its declared source.
func CheckConstraints(grant protocol.Grant, request, disclosed, business map[string]any) error {
	sources := map[string]map[string]any{"request": request, "disclosed": disclosed, "business": business}
	for key, limit := range grant.Rights.Constraints {
		source, name, _ := strings.Cut(key, ".")
		value := sources[source][name]
		if !matches(limit, value) {
			return protocol.Reject(protocol.PolicyDenied, grant.ID)
		}
	}
	return nil
}

func matches(limit protocol.Constraint, value any) bool {
	switch v := value.(type) {
	case string:
		return limit.AllowsString(v)
	case int:
		return limit.AllowsNumber(int64(v))
	case int64:
		return limit.AllowsNumber(v)
	case json.Number:
		n, err := v.Int64()
		return err == nil && limit.AllowsNumber(n)
	case float64:
		// JSON numbers decoded into an interface are floats. Accept only exact safe integers.
		if v < -9007199254740991 || v > 9007199254740991 {
			return false
		}
		n := int64(v)
		return float64(n) == v && limit.AllowsNumber(n)
	}
	return false
}
