package assistant

// W122GatewayEnv layers a launcher's settings env (--settings flag, then the
// user settings in its config dir, then the process environment) and selects
// the gateway base URL, key and custom headers. The node reads the settings
// files and supplies the three env maps.
func W122GatewayEnv(env, flag, user map[string]string) (base, key, headers string) {
	get := func(k string) string {
		if v, ok := flag[k]; v != "" || (k == "ANTHROPIC_CUSTOM_HEADERS" && ok) {
			return v
		}
		if v, ok := user[k]; v != "" || (k == "ANTHROPIC_CUSTOM_HEADERS" && ok) {
			return v
		}
		return env[k]
	}
	return w122FirstNonEmpty(get("ANTHROPIC_BASE_URL"), get("OPENAI_BASE_URL")),
		w122FirstNonEmpty(get("ANTHROPIC_AUTH_TOKEN"), get("ANTHROPIC_API_KEY"), get("OPENAI_API_KEY")),
		get("ANTHROPIC_CUSTOM_HEADERS")
}

func w122FirstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
