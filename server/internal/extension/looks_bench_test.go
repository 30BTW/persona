package extension

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func loadBenchLookExtension(b *testing.B, dir string) *Extension {
	b.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, ManifestFile))
	if err != nil {
		b.Fatal(err)
	}
	m, err := Parse(raw)
	if err != nil {
		b.Fatal(err)
	}
	return &Extension{
		Dir:      dir,
		Record:   Record{ID: m.ID, Version: m.Version},
		Full:     m,
		Manifest: m,
	}
}

// BenchmarkLookReportConstruction compares legacy inline BuildLookPackages against on-demand BuildLookRefs
// (cold and stat-cached) when marshaling the looks section of extensions.report.
func BenchmarkLookReportConstruction(b *testing.B) {
	dirs := []struct {
		name string
		dir  string
	}{
		{name: "example-looks", dir: examplePackage()},
	}
	customDir := filepath.Join("..", "..", "..", "extensions", "custom-looks")
	if _, err := os.Stat(filepath.Join(customDir, ManifestFile)); err == nil {
		dirs = append(dirs, struct {
			name string
			dir  string
		}{name: "custom-looks", dir: customDir})
	}
	for _, tc := range dirs {
		ext := loadBenchLookExtension(b, tc.dir)
		b.Run(tc.name+"/inline-BuildLookPackages", func(b *testing.B) {
			var payloadBytes int64
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				pkgs := BuildLookPackages(ext, nil)
				if len(pkgs) == 0 {
					b.Fatal("BuildLookPackages returned 0 packages")
				}
				raw, err := json.Marshal(pkgs)
				if err != nil {
					b.Fatal(err)
				}
				payloadBytes = int64(len(raw))
			}
			b.ReportMetric(float64(payloadBytes), "report-bytes/op")
		})
		b.Run(tc.name+"/refs-BuildLookRefs-cold", func(b *testing.B) {
			var payloadBytes int64
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				var cache LookRefCache
				refs := cache.BuildLookRefs(ext, nil)
				if len(refs) == 0 {
					b.Fatal("BuildLookRefs returned 0 refs")
				}
				raw, err := json.Marshal(refs)
				if err != nil {
					b.Fatal(err)
				}
				payloadBytes = int64(len(raw))
			}
			b.ReportMetric(float64(payloadBytes), "report-bytes/op")
		})
		b.Run(tc.name+"/refs-BuildLookRefs-warm", func(b *testing.B) {
			var cache LookRefCache
			if refs := cache.BuildLookRefs(ext, nil); len(refs) == 0 {
				b.Fatal("BuildLookRefs warm seed returned 0 refs")
			}
			var payloadBytes int64
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				refs := cache.BuildLookRefs(ext, nil)
				if len(refs) == 0 {
					b.Fatal("BuildLookRefs returned 0 refs")
				}
				raw, err := json.Marshal(refs)
				if err != nil {
					b.Fatal(err)
				}
				payloadBytes = int64(len(raw))
			}
			b.ReportMetric(float64(payloadBytes), "report-bytes/op")
		})
	}
}
