package judge

import (
	"strings"
	"testing"
)

func toolBody(model string) (map[string]any, map[string]any) {
	schema := map[string]any{
		"type":       "object",
		"properties": map[string]any{"a": map[string]any{"type": "string"}, "b": map[string]any{"type": "string"}},
		"required":   []string{"a"},
	}
	return map[string]any{
		"model":      model,
		"max_tokens": 512,
		"system":     []map[string]any{{"type": "text", "text": "sys"}},
		"tools":      []map[string]any{{"name": "verdict", "input_schema": schema}},
	}, schema
}

func TestForceToolKeepsTheForcedCallOnHaiku(t *testing.T) {
	for _, m := range []string{"claude-haiku-5-5", "claude-sonnet-4-6"} {
		b, _ := toolBody(m)
		forceTool(b, "verdict")
		tc := b["tool_choice"].(map[string]any)
		if tc["type"] != "tool" || tc["name"] != "verdict" || b["max_tokens"] != 512 ||
			b["output_config"] != nil || len(b["system"].([]map[string]any)) != 1 {
			t.Errorf("%s: body = %v", m, b)
		}
		if _, strict := b["tools"].([]map[string]any)[0]["strict"]; strict {
			t.Errorf("%s: forced path should not mark the tool strict", m)
		}
	}
}

func TestForceToolUsesAStrictAutoToolOnFiveFiveModels(t *testing.T) {
	for _, m := range []string{"claude-sonnet-5-6", "claude-sonnet-5-5", "claude-opus-5-5", "claude-fable-5-2"} {
		b, schema := toolBody(m)
		forceTool(b, "verdict")
		if b["tool_choice"].(map[string]any)["type"] != "auto" {
			t.Errorf("%s: tool_choice = %v", m, b["tool_choice"])
		}
		if b["output_config"].(map[string]any)["effort"] != "low" || b["max_tokens"] != 512+4096 {
			t.Errorf("%s: effort/max_tokens = %v / %v", m, b["output_config"], b["max_tokens"])
		}
		tool := b["tools"].([]map[string]any)[0]
		in := tool["input_schema"].(map[string]any)
		if tool["strict"] != true || in["additionalProperties"] != false || strings.Join(in["required"].([]string), ",") != "a,b" {
			t.Errorf("%s: tool = %v", m, tool)
		}
		sys := b["system"].([]map[string]any)
		if len(sys) != 2 || !strings.Contains(sys[1]["text"].(string), "calling the verdict tool") {
			t.Errorf("%s: system = %v", m, sys)
		}
		if _, ok := schema["additionalProperties"]; ok || len(schema["required"].([]string)) != 1 {
			t.Errorf("%s: shared schema modified: %v", m, schema)
		}
	}
}
