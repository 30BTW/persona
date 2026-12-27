// Package deployreleasefile is a reference deployment_verifiers extension that verifies live
// deployments by reading a local JSON release ledger file.
//
//persona:layer application
package deployreleasefile

import _ "embed"

// Manifest is the embedded extension manifest.
//
//go:embed manifest.json
var Manifest []byte
