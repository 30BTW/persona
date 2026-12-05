package node

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func codexWebBundleReviewArgs(ctx context.Context, bin, dir string, p proto.ModelRunParams) ([]string, extwire.WebBundleReviewFailure) {
	if !filepath.IsAbs(bin) {
		return nil, extwire.ReviewUnavailable
	}

	// Codex's bundled model metadata can register tools independently of
	// feature flags, including apply_patch and the clock. Read the installed
	// CLI's bundled catalog without credentials or a provider request. Keep its
	// model IDs, defaults and limits while removing those tool declarations.
	cmd := exec.CommandContext(ctx, bin, "debug", "models", "--bundled")
	cmd.Dir = dir
	cmd.Env = append(webBundleReviewProcessEnv(), "HOME="+dir, "USERPROFILE="+dir, "CODEX_HOME="+dir,
		"PATH="+filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
	catalog := &cappedBuffer{max: 4 << 20}
	cmd.Stdout = catalog
	killGroupOnCancel(cmd)
	if err := cmd.Run(); err != nil || catalog.dropped > 0 {
		if ctx.Err() != nil {
			return nil, extwire.ReviewTimeout
		}
		return nil, extwire.ReviewIsolation
	}
	data := codexToolFreeCatalog(catalog.buf)
	if len(data) == 0 {
		return nil, extwire.ReviewIsolation
	}
	catalogPath, err := writeTempFile(dir, "models.json", string(data))
	if err != nil {
		return nil, extwire.ReviewUnavailable
	}
	args, err := codexModelRunArgs(p, dir)
	if err != nil {
		return nil, extwire.ReviewUnavailable
	}
	// These top-level flags apply before Codex initializes the exec turn.
	return append([]string{
		"-c", "model_catalog_json=" + tomlString(catalogPath),
		"-c", "project_doc_max_bytes=0",
		"-c", "tools.experimental_request_user_input.enabled=false",
		"-c", "tools.update_plan.enabled=false",
		"--disable", "current_time_reminder",
	}, args...), ""
}

func codexToolFreeCatalog(raw []byte) []byte {
	// Pass through metadata from this binary so its own model catalog
	// schema, pricing, context windows and reasoning defaults stay intact.
	var catalog struct {
		Models []map[string]json.RawMessage `json:"models"`
	}
	if json.Unmarshal(raw, &catalog) != nil || len(catalog.Models) == 0 {
		return nil
	}
	for _, model := range catalog.Models {
		if len(model["slug"]) == 0 {
			return nil
		}
		model["shell_type"] = json.RawMessage(`"disabled"`)
		model["tool_mode"] = json.RawMessage(`"direct"`)
		model["multi_agent_version"] = json.RawMessage(`"disabled"`)
		model["apply_patch_tool_type"] = json.RawMessage(`null`)
		model["experimental_supported_tools"] = json.RawMessage(`[]`)
		model["supports_search_tool"] = json.RawMessage(`false`)
		model["supports_experimental_context"] = json.RawMessage(`false`)
	}
	data, _ := json.Marshal(catalog)
	return data
}

func codexReviewIsolationError(text string) bool {
	return isIsolationFlagError(text) || strings.Contains(text, "unrecognized configuration setting") || strings.Contains(text, "failed to parse model_catalog_json")
}
