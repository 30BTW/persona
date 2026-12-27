package prompts

import (
	"strings"
	"testing"
)

// A disabled local index must not disable the durable writer.
func TestPrimaryWriterPromptReachable(t *testing.T) {
	got := RenderAssistantClaudeMD(AssistantClaudeMD{AutoMemoryOff: true, PrimaryMemoryWriter: true})
	only := RenderAssistantClaudeMD(AssistantClaudeMD{PrimaryMemoryWriter: true})
	if !strings.Contains(only, "MEMORY.md") || !strings.Contains(only, "memory_remember") || !strings.Contains(only, "private") {
		t.Fatal("missing local index, durable writer or privacy boundary")
	}
	t.Logf("start.go combination: memory_remember=%v do-not-write=%v; writer only: memory_remember=%v",
		strings.Contains(got, "memory_remember"), strings.Contains(got, "Do not write memory: auto memory is off"), strings.Contains(only, "memory_remember"))
	if !strings.Contains(got, "memory_remember") || strings.Contains(got, "Do not write memory: auto memory is off") {
		t.Error("writer on, CLAUDE.md never mentions memory_remember")
	}
}

func TestPrimaryWriterStartupProfiles(t *testing.T) {
	for _, off := range []bool{false, true} {
		check := func(text string) {
			t.Helper()
			for _, want := range []string{"memory_remember", "kb_update", "Never just say", "Check the result", "About me"} {
				if !strings.Contains(text, want) {
					t.Errorf("missing %q", want)
				}
			}
			for _, local := range []string{"MEMORY.md", "frontmatter", "name:", "description:", "metadata:", "type: user", "[Title](file.md)"} {
				if strings.Contains(text, local) == off {
					t.Errorf("auto off %t: wrong local guidance for %q", off, local)
				}
			}
		}
		for _, direct := range []bool{false, true} {
			for _, nonClaude := range []bool{false, true} {
				for _, slim := range []bool{false, true} {
					text := RenderAssistantClaudeMD(AssistantClaudeMD{Direct: direct, NonClaude: nonClaude, PromptRuntimeSlim: slim, PrimaryMemoryWriter: true, AutoMemoryOff: off})
					if strings.Count(text, "## Memory") != 1 {
						t.Fatal("missing or duplicate startup section")
					}
					check(text)
				}
			}
		}
		dir := "/memory"
		if off {
			dir = ""
		}
		check(RenderCodexMemory(CodexMemory{Dir: dir, PrimaryMemoryWriter: true}))
		for _, standing := range []bool{false, true} {
			text := RenderRuntimeInstructions(RuntimeInstructions{Dir: dir, Standing: standing, MemoryTools: !standing, PrimaryMemoryWriter: true})
			check(text)
			if !off && strings.Contains(text, "memory_write") == standing {
				t.Error("incorrect remote tool guidance")
			}
		}
	}
}
