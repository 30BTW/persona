package proactive

import (
	"strings"
	"testing"
)

func TestSanitizeOutboundRedactsExtendedSecrets(t *testing.T) {
	secrets := []string{
		"sec_client_secret_val",
		"rt_refresh_token_val",
		"dev_device_code_val",
		"t_tenant_tok_secret",
		"u_user_tok_secret",
		"0123456789abcdef0123456789abcdef",
		"sealed:v1:YWJjZGVmZ2hpamtsbW5vcA==",
	}
	input := strings.Join([]string{
		"client_secret=" + secrets[0],
		"refresh_token: " + secrets[1],
		"device_code=" + secrets[2],
		"tenant_access_token=" + secrets[3],
		"user_access_token=" + secrets[4],
		"bot_secrets_key=" + secrets[5],
		"ciphertext " + secrets[6],
	}, " | ")

	got := SanitizeOutbound(input)
	for _, s := range secrets {
		if strings.Contains(got, s) {
			t.Fatalf("SanitizeOutbound leaked %q in %q", s, got)
		}
	}
}
