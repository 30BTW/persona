package healthclaim

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/db"
)

// InstallationReady reports whether the verified installation may take Health over.
func InstallationReady(in *db.HealthMigrationInstallation) bool {
	return in != nil && in.Official && in.Signed && !in.Remote && in.Problem == "" &&
		in.GrantsComplete && in.ContributionsComplete && in.ConverterSupported &&
		in.Target.StorageKey != "" && in.Target.SpaceID != "" &&
		in.Target.InstallationGeneration > 0 && in.Target.PackageDigest != ""
}

// InstallationBlockers names what keeps the installation from taking Health over.
func InstallationBlockers(in *db.HealthMigrationInstallation) []string {
	var out []string
	if in == nil {
		return []string{"installation_unavailable"}
	}
	if !in.Official || !in.Signed {
		out = append(out, "official_signed_local_package")
	}
	if in.Remote {
		out = append(out, "record_remote_nil")
	}
	if in.Problem != "" {
		out = append(out, "package_problem")
	}
	if !in.GrantsComplete {
		out = append(out, "recordstore_grants")
	}
	if !in.ContributionsComplete {
		out = append(out, "required_contributions")
	}
	if !in.ConverterSupported {
		out = append(out, "source_and_converter_format")
	}
	return out
}

// RecoveryGuidance is what the owner can do after an interrupted claim.
func RecoveryGuidance(manifest db.HealthMigrationRecoveryManifest) []string {
	if len(manifest.AllowedDirections) > 0 {
		return append([]string(nil), manifest.AllowedDirections...)
	}
	switch manifest.Phase {
	case "CLAIMED":
		return []string{"claimed_read_only", "do_not_restore_legacy_writes"}
	case "ABORTED":
		return []string{"legacy_authority_restored", "retry_preflight_after_fix"}
	default:
		return []string{"inspect_failure_diagnostics", "retry_resume_or_abort_after_proof"}
	}
}

// NewMigrationID makes the id of one claim attempt.
func NewMigrationID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return "hm4_" + hex.EncodeToString(raw[:]), nil
}

// VerificationDigest binds the claim to the exact verified readback.
func VerificationDigest(readback *db.HealthMigrationVerificationReadback) [32]byte {
	if readback == nil {
		return [32]byte{}
	}
	raw, _ := json.Marshal(readback)
	return sha256.Sum256(raw)
}
