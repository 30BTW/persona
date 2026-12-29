package all

// retired_builtins.go is the data-only list of built-ins whose
// compiled copy a later release removes, each frozen at its last manifest and
// paired with an importer or a durable proof of previous use. It ships
// no program: the extension manager restores the row the built-in would have
// had under the generic guards, and the ordinary orphan takeover (#45088)
// continues it. An entry is inert while the built-in is still compiled in this
// build (the registry finds it), so a full build behaves as before.
//
// Core knows only the closed evidence kinds (receipt, setting key, connector
// credential, account table); every id and every concrete reference below is
// composition data. The store validates references against its own fixed
// allowlists and never builds SQL from an id or a free-form name.
//
// The first wave (`briefing`, `second-opinion`, `web-publishing`,
// `knowledge-history`) left the migrations.default_on_builtin.<id> receipt in
// v0.26/v0.27. The mail and GitHub connectors never wrote that receipt, so
// they carry their own durable proofs: non-empty mail_accounts, and the
// github_auth setting or a github connector credential row. Full also registers legacy imports
// in retired_imports.go. Core never shipped those programs. Recording
// is intentionally absent: it never wrote the receipt and its only usage
// evidence is the knowledge-base recordings directory plus the
// assistant_space_recordings table, outside the transactional evidence kinds;
// see docs/architecture/core-and-modules.md.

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

// retiredReceiptEvidence is the default-on bootstrap receipt every first-wave
// entry shares; the receipt key itself is derived from the entry id.
var retiredReceiptEvidence = []extension.RetiredEvidence{
	extension.NewRetiredEvidence(extension.RetiredEvidenceDefaultOnReceipt, ""),
}

func retiredBuiltins() map[string]extension.RetiredBuiltin {
	return map[string]extension.RetiredBuiltin{
		"briefing":          extension.NewRetiredBuiltin(retiredBriefingManifest, retiredReceiptEvidence...),
		"second-opinion":    extension.NewRetiredBuiltin(retiredSecondOpinionManifest, retiredReceiptEvidence...),
		"web-publishing":    extension.NewRetiredBuiltin(retiredWebPublishingManifest, retiredReceiptEvidence...),
		"knowledge-history": extension.NewRetiredBuiltin(retiredKnowledgeHistoryManifest, retiredReceiptEvidence...),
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
