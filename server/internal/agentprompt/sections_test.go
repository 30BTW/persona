package agentprompt

import "testing"

func TestDeferredTaskPromptKeepsAttachmentsLast(t *testing.T) {
	combined := DeferredTaskPrompt("Task body.\n\n<attached_images>/tmp/1.png</attached_images>", map[string]any{
		"task_instructions": "Leader rule.",
		"task_attachments":  "Attachment note.",
	})
	want := "Task body.\n\nLeader rule.\n\nAttachment note.\n\n<attached_images>/tmp/1.png</attached_images>"
	if combined != want {
		t.Fatalf("DeferredTaskPrompt = %q, want %q", combined, want)
	}
}

func TestDeferredTaskPromptDedicatedOmitsTaskInstructionsAndKeepsAttachmentsLast(t *testing.T) {
	params := map[string]any{
		"task_instructions": "Leader rule.",
		"task_attachments":  "Attachment note.",
	}
	prompt := "Task body.\n\n<attached_images>/tmp/1.png</attached_images>"
	gotDedicated := DeferredTaskPromptForChannel(prompt, params, true)
	wantDedicated := "Task body.\n\nAttachment note.\n\n<attached_images>/tmp/1.png</attached_images>"
	if gotDedicated != wantDedicated {
		t.Fatalf("DeferredTaskPromptForChannel(true) = %q, want %q", gotDedicated, wantDedicated)
	}
	gotFallback := DeferredTaskPromptForChannel(prompt, params, false)
	wantFallback := "Task body.\n\nLeader rule.\n\nAttachment note.\n\n<attached_images>/tmp/1.png</attached_images>"
	if gotFallback != wantFallback {
		t.Fatalf("DeferredTaskPromptForChannel(false) = %q, want %q", gotFallback, wantFallback)
	}
}
