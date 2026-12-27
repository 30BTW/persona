package proto

// FeatureLauncherRemoteBaseURLs advertises tiered cross-computer Base URLs for a Persona-managed provider:
// remote_base_url and machine_base_urls on POST / PUT /api/v1/launchers (docs/integrations/launchers.md
// "Tiered Base URLs"). An older hub accepts the unknown fields and keeps its stored values, so clients offer the
// address fields only when the hub lists this flag.
const FeatureLauncherRemoteBaseURLs = "launcher_remote_base_urls"

func init() { Features = append(Features, FeatureLauncherRemoteBaseURLs) }
