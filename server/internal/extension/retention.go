package extension

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

func (r *Registry) prepareReinstall(ctx context.Context, row *Record) error {
	store, ok := r.store.(StorageRetentionStore)
	if !ok {
		return nil
	}
	if err := store.PrepareExtensionReinstall(ctx, row); err != nil {
		return err
	}
	if !row.NewInstallation || !row.ExpectedRetention.IsZero() || row.BuiltinPredecessor {
		return nil
	}
	for _, parent := range []string{"data", "backups"} {
		entries, err := os.ReadDir(filepath.Join(r.dir, parent, row.ID))
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if len(entries) != 0 {
			return ErrIdentity
		}
	}
	return nil
}

func (record Record) DataProvider() string {
	if record.Origin == "" {
		return ""
	}
	digest := ""
	if record.MarketKey == "" && !strings.HasPrefix(record.Origin, "remote:") {
		digest = record.PackageDigest
		if digest == "" {
			return ""
		}
	}
	identity, _ := json.Marshal([3]string{record.Origin, record.MarketKey, digest})
	sum := sha256.Sum256(identity)
	return hex.EncodeToString(sum[:])
}

func (record Record) AcceptsData(provider, version string) bool {
	if provider == "" || provider != record.DataProvider() {
		return false
	}
	before, oldErr := ParseVersion(version)
	after, newErr := ParseVersion(record.Version)
	return oldErr == nil && newErr == nil && before.rawCore[0] == after.rawCore[0] &&
		(before.rawCore[0] != "0" || before.rawCore[1] == after.rawCore[1]) && after.Compare(before) >= 0
}

func (field Field) retainable() bool {
	if field.Confirm != "" || field.Secret != nil || field.ClearsSecret || field.Section == SectionConnection || field.Format != "" {
		return false
	}
	if field.Items != nil && !field.Items.retainable() {
		return false
	}
	for _, child := range field.Fields {
		if !child.retainable() {
			return false
		}
	}
	return true
}

func (schema *Schema) preferences(raw json.RawMessage) json.RawMessage {
	var values map[string]json.RawMessage
	if schema == nil || json.Unmarshal(raw, &values) != nil {
		return json.RawMessage(`{}`)
	}
	kept := make(map[string]json.RawMessage)
	for _, field := range schema.Fields {
		if value, ok := values[field.Name]; ok && field.retainable() {
			kept[field.Name] = value
		}
	}
	config, _ := json.Marshal(kept)
	return config
}
