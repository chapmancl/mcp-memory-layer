package api

import (
	"encoding/json"
	"log"
	"net/http"
	"strings"

	"gomcp/mongo"
)

// Version is injected at build time via -ldflags "-X gomcp/api.Version=<tag>".
// Falls back to "dev" when not set.
var Version = "dev"

// buildLLMTools converts an EndpointConfig into a slice of Bedrock toolSpec
// objects ready for direct consumption by an LLM agent.
func buildLLMTools(cfg *mongo.EndpointConfig) []map[string]any {
	out := make([]map[string]any, 0, len(cfg.Tools))
	for i := range cfg.Tools {
		t := &cfg.Tools[i]

		skipParams := map[string]bool{}
		if t.Collection != "" {
			skipParams["collection"] = true
		}
		if t.Pipeline != nil {
			skipParams["pipeline"] = true
		}
		if len(t.Filter) > 0 {
			skipParams["filter"] = true
		}
		if len(t.Update) > 0 {
			skipParams["update"] = true
		}

		description := t.Description
		if t.Returns != "" {
			description += "\n\nReturns:\n\t" + t.Returns
		}

		properties := map[string]any{}
		for pName, p := range t.Parameters {
			if skipParams[pName] {
				continue
			}
			jsonType := resolveJSONType(p)
			desc := p.Description
			if len(p.SupportedFields) > 0 {
				desc += "\nSupported fields: " + strings.Join(p.SupportedFields, ", ")
			}
			if len(p.ExampleUsage) > 0 {
				desc += "\nExamples: " + strings.Join(p.ExampleUsage, "; ")
			}
			prop := map[string]any{
				"type":        jsonType,
				"description": desc,
			}
			if p.Default != nil {
				prop["default"] = p.Default
			}
			if p.Constraints != "" {
				prop["constraints"] = p.Constraints
			}
			properties[pName] = prop
		}

		var required []string
		for _, r := range t.Required {
			if !skipParams[r] {
				required = append(required, r)
			}
		}
		if required == nil {
			required = []string{}
		}

		out = append(out, map[string]any{
			"toolSpec": map[string]any{
				"name":        t.ToolName,
				"description": description,
				"inputSchema": map[string]any{
					"json": map[string]any{
						"type":       "object",
						"properties": properties,
						"required":   required,
					},
				},
			},
		})
	}
	return out
}

// resolveJSONType maps a ParameterDef to a JSON Schema type string.
func resolveJSONType(p mongo.ParameterDef) string {
	if p.JSONType != "" {
		return p.JSONType
	}
	pythonToJSON := map[string]string{
		"str":    "string",
		"int":    "integer",
		"float":  "number",
		"bool":   "boolean",
		"list":   "array",
		"List":   "array",
		"dict":   "object",
		"Dict":   "object",
		"string": "string",
	}
	if t, ok := pythonToJSON[p.PythonType]; ok {
		return t
	}
	if p.PythonType != "" {
		if len(p.PythonType) > 9 && p.PythonType[:9] == "Optional[" {
			inner := p.PythonType[9 : len(p.PythonType)-1]
			return resolveJSONType(mongo.ParameterDef{PythonType: inner})
		}
	}
	return "string"
}

// writeJSON writes v as JSON with Content-Type application/json.
func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("[api] writeJSON: %v", err)
	}
}
