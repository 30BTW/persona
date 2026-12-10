package tooltelemetry

import (
	"bytes"
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
)

func (c Catalog) inspectTool(tool proto.Tool, scene toolfold.Scene, p pins, declared func(string) toolfold.Sensitivity, now time.Time) (assistantwire.CapabilityToolInspection, error) {
	effective, defaults, _ := c.loadingReport(scene, p, declared, now)
	return renderToolInspection(tool, assistantwire.CapabilityToolInspection{
		Kind: assistantwire.CapabilityTool, Name: tool.Name, Source: c.source(tool.Name, true), LoadingScene: scene.Name(),
		DefaultState:    cmp.Or(defaults[tool.Name], assistantwire.CapabilityStateExcluded),
		EffectiveState:  cmp.Or(effective[tool.Name], assistantwire.CapabilityStateExcluded),
		PinOverride:     p.mode(capabilityKey{assistantwire.CapabilityTool, tool.Name}, scene),
		SensitiveLocked: toolfold.SensitivityOf(tool.Name, declared) == toolfold.SensitivityHigh,
	})
}

func (c Catalog) inspectCompactTool(name string, p pins, declared func(string) toolfold.Sensitivity, now time.Time) (assistantwire.CapabilityToolInspection, bool, error) {
	compact := c.projectSOTAMain(p, declared, now)
	tool, ok := compact.definitions[name]
	if !ok {
		return assistantwire.CapabilityToolInspection{}, false, nil
	}
	entry := compact.describeTool(assistantwire.CapabilityUsageEntry{Name: name, SchemaBytes: compact.sizes[name]}, declared, 0)
	out, err := renderToolInspection(tool, assistantwire.CapabilityToolInspection{
		Kind: assistantwire.CapabilityTool, Name: name, Source: c.source(name, true), LoadingScene: toolfold.SceneMain.Name(),
		DefaultState: entry.DefaultState, EffectiveState: entry.EffectiveState, LoadingReason: entry.LoadingReason,
		PinOverride: p.mode(capabilityKey{assistantwire.CapabilityTool, name}, toolfold.SceneMain), SensitiveLocked: entry.SensitiveLocked,
	})
	out.Breakdown.TotalBytes = entry.SchemaBytes
	out.Breakdown.DeclarationOverheadBytes = toolfold.DeclarationOverhead
	return out, true, err
}

func renderToolInspection(tool proto.Tool, out assistantwire.CapabilityToolInspection) (assistantwire.CapabilityToolInspection, error) {
	// Marshal RawMessage with the same compaction and escaping as DefinitionBytes.
	schema, err := json.Marshal(tool.InputSchema)
	if err != nil {
		return assistantwire.CapabilityToolInspection{}, err
	}
	var formatted bytes.Buffer
	_ = json.Indent(&formatted, schema, "", "  ") // Marshal already validated the JSON.
	var definition any
	decoder := json.NewDecoder(bytes.NewReader(schema))
	decoder.UseNumber()
	_ = decoder.Decode(&definition)
	descriptionBytes := schemaDescriptionBytes(definition)
	properties, _ := definition.(map[string]any)
	out.Description, out.InputSchema = tool.Description, formatted.String()
	out.Breakdown = assistantwire.CapabilityToolBytes{
		TotalBytes:       toolfold.DefinitionBytes(tool.Name, tool.Description, tool.InputSchema),
		DescriptionBytes: len(tool.Description), SchemaBytes: len(schema),
		SchemaDescriptionBytes: descriptionBytes, SchemaStructureBytes: len(schema) - descriptionBytes,
	}
	out.Properties = inspectToolProperties(properties)
	return out, nil
}

func schemaDescriptionBytes(schema any) int {
	var size int
	switch schema := schema.(type) {
	case map[string]any:
		for name, value := range schema {
			if name == "description" {
				text, _ := value.(string)
				size += len(text)
			}
			size += schemaDescriptionBytes(value)
		}
	case []any:
		for _, value := range schema {
			size += schemaDescriptionBytes(value)
		}
	}
	return size
}

func inspectToolProperties(schema map[string]any) []assistantwire.CapabilityToolProperty {
	properties, _ := schema["properties"].(map[string]any)
	names, _ := schema["required"].([]any)
	required := make(map[string]bool, len(names))
	for _, name := range names {
		if name, ok := name.(string); ok {
			required[name] = true
		}
	}
	out := make([]assistantwire.CapabilityToolProperty, 0, len(properties))
	for name, value := range properties {
		definition, _ := value.(map[string]any)
		description, _ := definition["description"].(string)
		entry, _ := json.Marshal(map[string]any{name: value})
		out = append(out, assistantwire.CapabilityToolProperty{Name: name, Type: schemaTypeLabel(definition["type"]),
			Required: required[name], Description: description, Bytes: len(entry) - 2}) // exclude enclosing braces
	}
	slices.SortFunc(out, func(a, b assistantwire.CapabilityToolProperty) int {
		return cmp.Or(cmp.Compare(b.Bytes, a.Bytes), cmp.Compare(a.Name, b.Name))
	})
	return out
}

func schemaTypeLabel(value any) assistantwire.CapabilitySchemaType {
	switch value := value.(type) {
	case string:
		return assistantwire.CapabilitySchemaType(value)
	case []any:
		names := make([]string, 0, len(value))
		for _, entry := range value {
			if name, ok := entry.(string); ok {
				names = append(names, name)
			}
		}
		return assistantwire.CapabilitySchemaType(strings.Join(names, " | "))
	}
	return ""
}
