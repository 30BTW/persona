package local

import (
	"encoding/json"
	"testing"
)

// TestSpaceSettingsNullObjectsStayWritable reproduces a Claude settings
// document whose "permissions" or "env" value is an explicit JSON null.
// Decoding null into a map yields nil, and the merge writes into those maps;
// they must be initialized so applying Space settings never panics.
func TestSpaceSettingsNullObjectsStayWritable(t *testing.T) {
	settings, err := decodeSettings([]byte(`{"permissions":null,"env":null}`))
	if err != nil {
		t.Fatalf("decode settings: %v", err)
	}

	permissions := settings.object("permissions")
	permissions.setStrings("additionalDirectories", []string{"/space"})
	permissions.setStrings("deny", []string{"Edit(/space/CLAUDE.md)"})
	settings.setObject("permissions", permissions)

	env := settings.object("env")
	env.setString(categoriesEnv, "health")
	settings.setObject("env", env)

	raw, err := json.Marshal(settings)
	if err != nil {
		t.Fatalf("marshal settings: %v", err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal merged settings: %v", err)
	}
	var perms struct {
		AdditionalDirectories []string `json:"additionalDirectories"`
		Deny                  []string `json:"deny"`
	}
	if err := json.Unmarshal(got["permissions"], &perms); err != nil {
		t.Fatalf("permissions must be an object, got %s: %v", got["permissions"], err)
	}
	if len(perms.AdditionalDirectories) != 1 || perms.AdditionalDirectories[0] != "/space" {
		t.Fatalf("additionalDirectories = %v", perms.AdditionalDirectories)
	}
	if len(perms.Deny) != 1 {
		t.Fatalf("deny = %v", perms.Deny)
	}
	var envMap map[string]string
	if err := json.Unmarshal(got["env"], &envMap); err != nil {
		t.Fatalf("env must be an object, got %s: %v", got["env"], err)
	}
	if envMap[categoriesEnv] != "health" {
		t.Fatalf("%s = %q, want health", categoriesEnv, envMap[categoriesEnv])
	}
}
