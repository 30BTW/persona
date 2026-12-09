package titlelang

import "testing"

// UX review G16: an English kebab/snake slug must be recognized as a non-readable agent title shape.
func TestIsSlugTitle(t *testing.T) {
	slugs := []string{
		"list-persona-hub-files",
		"list_persona_hub_files",
		"fix-image-export-now",
		"a-b-c",
	}
	for _, in := range slugs {
		if !IsSlugTitle(in) {
			t.Errorf("IsSlugTitle(%q) = false, want true", in)
		}
	}
	readable := []string{
		"List persona hub files",
		"整理 Persona 测试目录文件",
		"修复导出图片的问题",
		"Fix image export",
		"fix-bug", // two segments: a terse phrase, not the observed slug shape
		"",
	}
	for _, in := range readable {
		if IsSlugTitle(in) {
			t.Errorf("IsSlugTitle(%q) = true, want false", in)
		}
	}
}
