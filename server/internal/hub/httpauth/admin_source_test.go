package httpauth_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
)

func TestEditHubJSONKeepsWhatItDoesNotKnow(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hub.json")
	orig := `{
    "listen": ":18660",
    "token": "abc",
    "zzz_future": {"nested": [1, 2, {"a": "<b>"}]},
    "machines": [{"id": "a", "kind": "ssh", "ssh_host": "a", "x_extra": true}],
    "public": {"advertise_ipv6": false, "other": 1}
}`
	if err := os.WriteFile(path, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	err := httpauth.EditHubJSON(dir, func(o *httpauth.JSONObject) error {
		if err := o.Set("name", "家里"); err != nil {
			return err
		}
		public, err := o.Object("public")
		if err != nil {
			return err
		}
		if err := public.Set("tls_listen", ":18662"); err != nil {
			return err
		}
		o.SetObject("public", public)
		admin, _ := o.Object("admin")
		_ = admin.Set("access", "loopback")
		o.SetObject("admin", admin)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	st, _ := os.Stat(path)
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
	want := `{
  "listen": ":18660",
  "token": "abc",
  "zzz_future": {
    "nested": [
      1,
      2,
      {
        "a": "<b>"
      }
    ]
  },
  "machines": [
    {
      "id": "a",
      "kind": "ssh",
      "ssh_host": "a",
      "x_extra": true
    }
  ],
  "public": {
    "advertise_ipv6": false,
    "other": 1,
    "tls_listen": ":18662"
  },
  "name": "家里",
  "admin": {
    "access": "loopback"
  }
}
`
	if string(b) != want {
		t.Fatalf("got\n%s", b)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "hub.json.tmp-") || strings.HasPrefix(e.Name(), ".hub.json.") {
			t.Fatalf("temporary file left: %s", e.Name())
		}
	}
	// Not an object: refused, the file stays as it was.
	_ = os.WriteFile(path, []byte(`[1,2]`), 0o600)
	if err := httpauth.EditHubJSON(dir, func(o *httpauth.JSONObject) error { return o.Set("x", 1) }); err == nil {
		t.Fatal("edited a non-object")
	}
	if b, _ := os.ReadFile(path); string(b) != `[1,2]` {
		t.Fatalf("changed: %s", b)
	}
}
