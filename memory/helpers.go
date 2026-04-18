// Package memory contains all MCP tool handlers for the autonomous LLM memory
// layer. Handlers self-register into the tools registry via init() so main.go
// only needs a blank import: _ "gomcp/memory".
package memory

import (
	"gomcp/auth"
	"gomcp/memservice"
)

// resolveUsername resolves the effective username for a memory operation.
//
// Three cases:
//   - explicit == "_"  → caller explicitly wants no username (agent-wide memory); return "".
//   - explicit != ""  → use as-is.
//   - explicit == ""  → LLM omitted the field; fall back to token AgentName so the
//                       LLM doesn't accidentally create unscoped memories in a user session.
func resolveUsername(explicit string, tok *auth.Token) string {
	if explicit == "_" {
		return ""
	}
	if explicit != "" {
		return explicit
	}
	if tok != nil {
		return tok.AgentName
	}
	return ""
}

// extractStringList safely pulls a []string from a generic args map.
func extractStringList(args map[string]any, key string) []string {
	v, ok := args[key]
	if !ok || v == nil {
		return nil
	}
	switch val := v.(type) {
	case []string:
		return val
	case []any:
		out := make([]string, 0, len(val))
		for _, x := range val {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// extractDict safely pulls a map[string]any from a generic args map.
func extractDict(args map[string]any, key string) map[string]any {
	v, ok := args[key]
	if !ok || v == nil {
		return nil
	}
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

// extractRelatedDocs pulls a []RelatedDoc from a generic args map.
// Expects a JSON array of objects with "id" and "relation" string fields.
func extractRelatedDocs(args map[string]any, key string) []memservice.RelatedDoc {
	v, ok := args[key]
	if !ok || v == nil {
		return nil
	}
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]memservice.RelatedDoc, 0, len(arr))
	for _, item := range arr {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		rd := memservice.RelatedDoc{}
		if id, ok := m["id"].(string); ok {
			rd.ID = id
		}
		if rel, ok := m["relation"].(string); ok {
			rd.Relation = rel
		}
		if rd.ID != "" {
			out = append(out, rd)
		}
	}
	return out
}
