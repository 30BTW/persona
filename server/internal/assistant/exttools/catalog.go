package exttools

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/proto"
)

// CatalogDigest fingerprints the visible list before runtime-specific folding.
// Canonicalize raw schemas without rounding numeric constraints through float64.
func CatalogDigest(tools []proto.Tool) (string, error) {
	definitions := make([]string, 0, len(tools))
	for _, tool := range tools {
		prefix := ""
		input := bytes.TrimSpace(tool.InputSchema)
		switch {
		case len(input) == 0:
			tool.InputSchema = nil
		case !json.Valid(input):
			// Keep malformed definitions distinct from valid JSON and from one another.
			prefix = "invalid:" + hex.EncodeToString(tool.InputSchema) + ":"
			tool.InputSchema = nil
		default:
			var schema any
			decoder := json.NewDecoder(bytes.NewReader(input))
			decoder.UseNumber()
			if err := decoder.Decode(&schema); err != nil {
				return "", err
			}
			raw, err := json.Marshal(schema)
			if err != nil {
				return "", err
			}
			tool.InputSchema = raw
		}
		definition, err := json.Marshal(tool)
		if err != nil {
			return "", err
		}
		definitions = append(definitions, prefix+string(definition))
	}
	slices.Sort(definitions)
	h := sha256.New()
	for _, definition := range definitions {
		h.Write([]byte(definition))
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// WireTools isolates a malformed extension schema so it cannot prevent JSON
// serialization of the rest of the catalog. Never edit the shared definitions.
func WireTools(tools []proto.Tool) []proto.Tool {
	var out []proto.Tool
	for i, tool := range tools {
		if len(tool.InputSchema) > 0 && !json.Valid(tool.InputSchema) {
			if out == nil {
				out = make([]proto.Tool, 0, len(tools))
				out = append(out, tools[:i]...)
			}
			if len(bytes.TrimSpace(tool.InputSchema)) != 0 {
				continue
			}
			tool.InputSchema = nil
		}
		if out != nil {
			out = append(out, tool)
		}
	}
	if out == nil {
		return tools
	}
	return out
}
