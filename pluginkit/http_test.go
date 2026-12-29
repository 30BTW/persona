package pluginkit

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSocket(t *testing.T) {
	const (
		ext    = "PERSONA_EXTENSION_SOCKET"
		plugin = "PERSONA_PLUGIN_SOCKET"
		legacy = "JARVIS_PLUGIN_SOCKET"
	)
	cases := []struct {
		name             string
		ext, plugin, old string
		want             string
	}{
		{name: "none", want: ""},
		{name: "current hub", ext: "/run/current.sock", want: "/run/current.sock"},
		{name: "renamed hub", plugin: "/run/plugin.sock", want: "/run/plugin.sock"},
		{name: "legacy hub", old: "/run/legacy.sock", want: "/run/legacy.sock"},
		{name: "precedence", ext: "/run/current.sock", plugin: "/run/plugin.sock", old: "/run/legacy.sock", want: "/run/current.sock"},
		{name: "plugin over legacy", plugin: "/run/plugin.sock", old: "/run/legacy.sock", want: "/run/plugin.sock"},
		// An empty value is no answer, as os.Getenv treats it: the next name is tried.
		{name: "empty current falls back", ext: "", plugin: "/run/plugin.sock", want: "/run/plugin.sock"},
		{name: "empty middle falls back", plugin: "", old: "/run/legacy.sock", want: "/run/legacy.sock"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(ext, tc.ext)
			t.Setenv(plugin, tc.plugin)
			t.Setenv(legacy, tc.old)
			if got := Socket(); got != tc.want {
				t.Errorf("Socket() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestServeHTTPRejectsInvalidPathsAndPreCanceledContext(t *testing.T) {
	t.Run("empty_path", func(t *testing.T) {
		err := ServeHTTP(context.Background(), "", http.NotFoundHandler())
		if err == nil || !strings.Contains(err.Error(), "empty unix socket path") {
			t.Fatalf("ServeHTTP(\"\") = %v, want empty unix socket path error", err)
		}
	})

	t.Run("pre_canceled_context_does_not_remove_existing_path", func(t *testing.T) {
		sock := filepath.Join(t.TempDir(), "keep.sock")
		if err := os.WriteFile(sock, []byte("untouched"), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		if err := ServeHTTP(ctx, sock, http.NotFoundHandler()); err != nil {
			t.Fatalf("ServeHTTP(canceled) = %v, want nil", err)
		}
		got, err := os.ReadFile(sock)
		if err != nil || string(got) != "untouched" {
			t.Fatalf("pre-canceled ServeHTTP touched existing path: (%q, %v)", string(got), err)
		}
	})

	t.Run("empty_and_non_empty_directory_rejected_without_deletion", func(t *testing.T) {
		emptyDir := filepath.Join(t.TempDir(), "empty-dir")
		if err := os.Mkdir(emptyDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := ServeHTTP(context.Background(), emptyDir, http.NotFoundHandler()); err == nil || !strings.Contains(err.Error(), "directory") {
			t.Fatalf("ServeHTTP(emptyDir) = %v, want directory error", err)
		}
		if fi, err := os.Lstat(emptyDir); err != nil || !fi.IsDir() {
			t.Fatalf("empty directory was unexpectedly removed: (%v, %v)", fi, err)
		}

		nonEmptyDir := filepath.Join(t.TempDir(), "non-empty-dir")
		if err := os.Mkdir(nonEmptyDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(nonEmptyDir, "child"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := ServeHTTP(context.Background(), nonEmptyDir, http.NotFoundHandler()); err == nil || !strings.Contains(err.Error(), "directory") {
			t.Fatalf("ServeHTTP(nonEmptyDir) = %v, want directory error", err)
		}
	})
}
