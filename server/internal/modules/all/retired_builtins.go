package all

// retired_builtins.go is the data-only list of built-ins whose
// compiled copy a later release removes, each frozen at its last manifest and
// paired with an importer or a durable proof of previous use. It ships
// no program: the extension manager restores the row the built-in would have
// had under the generic guards, and the ordinary orphan takeover (#45088)
// continues it. An entry is inert while the built-in is still compiled in this
// build (the registry finds it), so a full build behaves as before.
//
// The four default-on programs left receipts once converted to standard
// extensions. Full also restores the defaults older managers would have
// received through a staged upgrade. Core never shipped those programs.
// Mail and GitHub retain their own proofs. Recording has no transactional
// proof here. See docs/architecture/core-and-modules.md.

import (
	_ "embed"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extension"
)

//go:embed retired_manifests/briefing.json
var retiredBriefingManifest []byte

//go:embed retired_manifests/second-opinion.json
var retiredSecondOpinionManifest []byte

//go:embed retired_manifests/web-publishing.json
var retiredWebPublishingManifest []byte

//go:embed retired_manifests/knowledge-history.json
var retiredKnowledgeHistoryManifest []byte

//go:embed retired_manifests/mail.json
var retiredMailManifest []byte

//go:embed retired_manifests/github.json
var retiredGitHubManifest []byte

func retiredBuiltins(extra ...extension.RetiredEvidence) map[string]extension.RetiredBuiltin {
	defaults := append([]extension.RetiredEvidence{
		extension.NewRetiredEvidence(extension.RetiredEvidenceDefaultOnReceipt, ""),
	}, extra...)
	return map[string]extension.RetiredBuiltin{
		"briefing":          extension.NewRetiredBuiltin(retiredBriefingManifest, defaults...),
		"second-opinion":    extension.NewRetiredBuiltin(retiredSecondOpinionManifest, defaults...),
		"web-publishing":    extension.NewRetiredBuiltin(retiredWebPublishingManifest, defaults...),
		"knowledge-history": extension.NewRetiredBuiltin(retiredKnowledgeHistoryManifest, defaults...),
		// Mail's pre-isolation accounts are the durable proof the connector ran;
		// the table name is validated against the store's fixed allowlist.
		"mail": extension.NewRetiredBuiltin(retiredMailManifest,
			extension.NewRetiredEvidence(extension.RetiredEvidenceAccountTable, "mail_accounts")),
		// GitHub: the owner's sign-in source choice or the connector credential.
		"github": extension.NewRetiredBuiltin(retiredGitHubManifest,
			extension.NewRetiredEvidence(extension.RetiredEvidenceSettingKey, "github_auth"),
			extension.NewRetiredEvidence(extension.RetiredEvidenceConnectorSecret, "github")),
	}
}

func programInBuild(id string) bool {
	_, compiled := builtinext.LookupProgram(id)
	return compiled
}
