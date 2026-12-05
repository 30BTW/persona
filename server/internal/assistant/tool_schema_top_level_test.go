//go:build !assistant_shard || assistant_tools_prompts

package assistant

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/toolfold"
)

// Claude clients drop a tool whose input schema has anyOf / oneOf / allOf at the top level (the Anthropic API does
// not accept them there), so no Claude session would see it. "At least one of" rules belong in the description and
// the handler's own checks, never at the top of the schema (todo_repository_links_add lost its links this way).
func TestToolSchemasHaveNoTopLevelCombinators(t *testing.T) {
	if len(toolNames) == 0 || len(agentToolNames) == 0 {
		t.Fatal("no tools to check")
	}
	seen := map[string]bool{}
	for _, name := range slices.Concat(toolNames, agentToolNames, agentKnowledgeToolNames, toolfold.TaskKernelToolNames) {
		if seen[name] {
			continue
		}
		seen[name] = true
		var schema map[string]json.RawMessage
		if err := json.Unmarshal(prompts.Tool(name).InputSchema, &schema); err != nil {
			t.Fatalf("%s: bad JSON schema: %v", name, err)
		}
		for _, key := range []string{"anyOf", "oneOf", "allOf"} {
			if _, has := schema[key]; has {
				t.Errorf("%s: input schema has top-level %s; Claude clients drop the whole tool, put the rule in the description", name, key)
			}
		}
	}
}

// interaction_answer carries arbitrary question text in values, not object keys. Its complete schema stays within the
// portable subset: no combinators or union-type arrays at any depth, and answer_items has one fixed object shape.
func TestInteractionAnswerSchemaHasPortableAnswerItems(t *testing.T) {
	tool := prompts.Tool("interaction_answer")
	if !strings.Contains(tool.Description, "including routed internal assistant cards") ||
		!strings.Contains(tool.Description, "never your own or a non-routed assistant card") {
		t.Errorf("description loses the routed-internal exception: %s", tool.Description)
	}
	raw := tool.InputSchema
	var schema struct {
		Properties struct {
			AnswerItems struct {
				Type  string `json:"type"`
				Items struct {
					Type                 string   `json:"type"`
					Required             []string `json:"required"`
					AdditionalProperties *bool    `json:"additionalProperties"`
					Properties           struct {
						Question struct {
							Type string `json:"type"`
						} `json:"question"`
						Options struct {
							Type     string `json:"type"`
							MinItems int    `json:"minItems"`
							Items    struct {
								Type string `json:"type"`
							} `json:"items"`
						} `json:"options"`
					} `json:"properties"`
				} `json:"items"`
			} `json:"answer_items"`
			Answers struct {
				Type string `json:"type"`
			} `json:"answers"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	items := schema.Properties.AnswerItems
	if items.Type != "array" || items.Items.Type != "object" {
		t.Errorf("answer_items = %q of %q, want an array of objects", items.Type, items.Items.Type)
	}
	if !slices.Equal(items.Items.Required, []string{"question", "options"}) {
		t.Errorf("answer_items required = %v", items.Items.Required)
	}
	if items.Items.AdditionalProperties == nil || *items.Items.AdditionalProperties {
		t.Error("answer_items items must reject additional properties")
	}
	properties := items.Items.Properties
	if properties.Question.Type != "string" || properties.Options.Type != "array" ||
		properties.Options.MinItems != 1 || properties.Options.Items.Type != "string" {
		t.Errorf("answer_items properties = %+v", properties)
	}
	if schema.Properties.Answers.Type != "object" {
		t.Errorf("legacy answers type = %q, want object", schema.Properties.Answers.Type)
	}

	var walk func(any, string)
	walk = func(node any, path string) {
		switch n := node.(type) {
		case map[string]any:
			for _, key := range []string{"anyOf", "oneOf", "allOf"} {
				if _, has := n[key]; has {
					t.Errorf("%s: %s is not portable", path, key)
				}
			}
			if types, ok := n["type"].([]any); ok {
				t.Errorf("%s: union type %v is not portable", path, types)
			}
			for key, child := range n {
				walk(child, path+"."+key)
			}
		case []any:
			for _, child := range n {
				walk(child, path+"[]")
			}
		}
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	walk(decoded, "interaction_answer")
}
