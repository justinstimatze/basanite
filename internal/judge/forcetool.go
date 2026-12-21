package judge

import (
	"sort"
	"strings"
)

// noForcedTool lists model prefixes that reject a forced tool_choice with a 400
// (Sonnet, Opus and Fable 5.5). Haiku 5.5 and older accept the forced call.
// This is the only place the list lives.
var noForcedTool = []string{"claude-sonnet-5-6", "claude-sonnet-5-5", "claude-opus-5-5", "claude-fable-5"}

func rejectsForcedTool(model string) bool {
	for _, p := range noForcedTool {
		if strings.HasPrefix(model, p) {
			return true
		}
	}
	return false
}

// forceTool sets body's tool_choice so the only answer is a call to the tool
// called name (already in body["tools"]). Models that accept a forced call get
// tool_choice tool. The others get the tool strict with a closed schema,
// tool_choice auto, effort low, 4096 extra max_tokens for thinking, and a
// trailing system line asking for exactly one call. The tool and schema maps
// the caller passed in are copied, not modified.
func forceTool(body map[string]any, name string) {
	model, _ := body["model"].(string)
	if !rejectsForcedTool(model) {
		body["tool_choice"] = map[string]any{"type": "tool", "name": name}
		return
	}
	tools, _ := body["tools"].([]map[string]any)
	out := make([]map[string]any, len(tools))
	for i, t := range tools {
		if t["name"] == name {
			c := make(map[string]any, len(t)+1)
			for k, v := range t {
				c[k] = v
			}
			c["strict"] = true
			if s, ok := t["input_schema"].(map[string]any); ok {
				c["input_schema"] = closedSchema(s)
			}
			t = c
		}
		out[i] = t
	}
	body["tools"] = out
	body["tool_choice"] = map[string]any{"type": "auto"}
	body["output_config"] = map[string]any{"effort": "low"}
	if n, ok := body["max_tokens"].(int); ok {
		body["max_tokens"] = n + 4096
	}
	sys, _ := body["system"].([]map[string]any)
	body["system"] = append(append([]map[string]any(nil), sys...), map[string]any{
		"type": "text",
		"text": "Answer only by calling the " + name + " tool, exactly once.",
	})
}

// closedSchema copies an object schema with additionalProperties false and
// every property required, as strict tools demand.
func closedSchema(s map[string]any) map[string]any {
	out := make(map[string]any, len(s)+1)
	for k, v := range s {
		out[k] = v
	}
	out["additionalProperties"] = false
	if props, ok := s["properties"].(map[string]any); ok {
		req := make([]string, 0, len(props))
		for k := range props {
			req = append(req, k)
		}
		sort.Strings(req)
		out["required"] = req
	}
	return out
}
