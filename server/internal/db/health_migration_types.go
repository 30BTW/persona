package db

// HealthMigrationInstallation is the verified package/space view supplied by the extension manager. It is a data
// record in the adapter package so application packages can alias it without raising exported-record ratchets.
type HealthMigrationInstallation struct {
	Target                HealthMigrationTarget `json:"target"`
	Official              bool                  `json:"official"`
	Signed                bool                  `json:"signed"`
	Remote                bool                  `json:"remote"`
	GrantsComplete        bool                  `json:"grants_complete"`
	ContributionsComplete bool                  `json:"contributions_complete"`
	ConverterSupported    bool                  `json:"converter_supported"`
	SupportedFormats      []int                 `json:"supported_formats,omitempty"`
	Problem               string                `json:"problem,omitempty"`
}

// HealthMigrationDomainResult is the normalized converter response. Ops use the same shape as the internal seed.
type HealthMigrationDomainResult struct {
	Version int                     `json:"version"`
	Counts  map[string]int64        `json:"counts,omitempty"`
	MaxSeq  int64                   `json:"max_seq,omitempty"`
	Digest  string                  `json:"digest,omitempty"`
	Ops     []HealthMigrationSeedOp `json:"ops,omitempty"`
}

// HealthMigrationBackupEvidence proves a protected, recoverable backup without carrying its path or credentials.
type HealthMigrationBackupEvidence struct {
	ID        string `json:"id"`
	Digest    string `json:"digest"`
	Verified  bool   `json:"verified"`
	Protected bool   `json:"protected"`
}

// HealthMigrationPreflightInput selects the expected epoch and supplies capacity/backup evidence.
type HealthMigrationPreflightInput struct {
	Epoch          int64                         `json:"epoch"`
	Backup         HealthMigrationBackupEvidence `json:"backup"`
	AvailableBytes int64                         `json:"available_bytes"`
}

// HealthMigrationCheck is one read-only admission result.
type HealthMigrationCheck struct {
	ID     string `json:"id"`
	Passed bool   `json:"passed"`
}

// HealthMigrationPreflightReport is the redacted, digest-bound result of the eleven checks.
type HealthMigrationPreflightReport struct {
	OK                   bool                          `json:"ok"`
	FormatVersion        int                           `json:"format_version"`
	ManagerID            string                        `json:"manager_id"`
	Epoch                int64                         `json:"epoch"`
	Target               HealthMigrationTarget         `json:"target"`
	GrantsDigest         string                        `json:"grants_digest"`
	SourceDigest         string                        `json:"source_digest"`
	SourceRows           int64                         `json:"source_rows"`
	SourceRelationBytes  int64                         `json:"source_relation_bytes"`
	DatabaseBytes        int64                         `json:"database_bytes"`
	AvailableBytes       int64                         `json:"available_bytes"`
	RequiredFreeBytes    int64                         `json:"required_free_bytes"`
	UnknownTells         int64                         `json:"unknown_tells"`
	HeldArchiveReconcile int64                         `json:"held_archive_reconcile"`
	ActiveTargetSpaces   int64                         `json:"active_target_spaces"`
	Backup               HealthMigrationBackupEvidence `json:"backup"`
	Checks               []HealthMigrationCheck        `json:"checks"`
	FailedChecks         []string                      `json:"failed_checks,omitempty"`
	Digest               string                        `json:"digest"`
}

// HealthMigrationConfirmation is the explicit owner act bound to every mutable preflight field. Token and assurance
// are hashed into the confirmation digest and never persisted as readable values.
type HealthMigrationConfirmation struct {
	Token                  string `json:"token"`
	OwnerAssurance         string `json:"owner_assurance"`
	ManagerID              string `json:"manager_id"`
	Epoch                  int64  `json:"epoch"`
	SpaceID                string `json:"space_id"`
	InstallationGeneration int64  `json:"installation_generation"`
	PackageDigest          string `json:"package_digest"`
	GrantsDigest           string `json:"grants_digest"`
	FormatVersion          int    `json:"format_version"`
	PreflightDigest        string `json:"preflight_digest"`
}
