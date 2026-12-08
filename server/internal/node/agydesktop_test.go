package node

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgyWorkspaceCwdAndSystemMessageMeta(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "leading workspace context inside USER_REQUEST",
			raw: "<USER_REQUEST>\nContent of persona-context:///workspace.txt:\n<persona-context>\n" +
				"Working directory: /Users/dev/repos/persona/\n</persona-context>\n\nFix the build\n</USER_REQUEST>",
			want: "/Users/dev/repos/persona",
		},
		{
			name: "workspace after snapshot context block",
			raw: "Content of persona-context:///snapshot.txt:\n<persona-context>\nBranch: main\n</persona-context>\n\n" +
				"Content of persona-context:///workspace.txt:\n<persona-context>\nWorking directory: /workspace/app\n</persona-context>\n\nRun tests",
			want: "/workspace/app",
		},
		{
			name: "spoofed workspace context inside prompt body ignored",
			raw: "<USER_REQUEST>\nPlease check this example:\nContent of persona-context:///workspace.txt:\n" +
				"<persona-context>\nWorking directory: /etc/spoofed\n</persona-context>\n</USER_REQUEST>",
			want: "",
		},
		{
			name: "relative path rejected",
			raw:  "Content of persona-context:///workspace.txt:\n<persona-context>\nWorking directory: relative/dir\n</persona-context>\n\nhi",
			want: "",
		},
		{
			name: "NUL byte rejected",
			raw:  "Content of persona-context:///workspace.txt:\n<persona-context>\nWorking directory: /tmp/a\x00b\n</persona-context>\n\nhi",
			want: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := agyWorkspaceCwd(tc.raw); got != tc.want {
				t.Fatalf("agyWorkspaceCwd() = %q, want %q", got, tc.want)
			}
		})
	}

	parentUUID := "aaaa1111-2222-4333-8444-555566667777"
	sysRaw := "The following is a <SYSTEM_MESSAGE> not actually sent by the user.\n\n<SYSTEM_MESSAGE>\n" +
		"[Message] timestamp=2026-11-30T04:37:15Z sender=" + parentUUID + "/task-4 priority=MESSAGE_PRIORITY_HIGH " +
		"content=Audit the payment gateway retry loop\nAdditional detail line\n</SYSTEM_MESSAGE>"
	gotParent, gotPrompt := agySystemMessageMeta(sysRaw)
	if gotParent != parentUUID {
		t.Fatalf("parentID = %q, want %q", gotParent, parentUUID)
	}
	if gotPrompt != "Audit the payment gateway retry loop\nAdditional detail line" {
		t.Fatalf("prompt = %q", gotPrompt)
	}

	// Plain non-[Message] system messages are ignored so generic notices never become titles.
	if p, pr := agySystemMessageMeta("<SYSTEM_MESSAGE>internal reminder</SYSTEM_MESSAGE>"); p != "" || pr != "" {
		t.Fatalf("non-Message system envelope yielded (%q, %q), want empty", p, pr)
	}
}

func TestAgyDesktopEnrichCwdAndTitle(t *testing.T) {
	n, _ := testNode(t)
	desktopRoot := t.TempDir()
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", desktopRoot)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", t.TempDir())

	rootID := "11111111-2222-4333-8444-555555555555"
	subID := "22222222-3333-4444-8555-666666666666"
	diskOnlySubID := "33333333-4444-4555-8666-777777777777"
	diskParentID := "44444444-5555-4666-8777-888888888888"
	noTranscriptID := "55555555-6666-4777-8888-999999999999"
	titledID := "66666666-7777-4888-8999-aaaaaaaaaaaa"
	manualID := "77777777-8888-4999-8aaa-bbbbbbbbbbbb"

	repoDir := filepath.Join(n.home, "repos", "persona")
	otherRepoDir := filepath.Join(n.home, "repos", "other-service")

	agyTestFile(t, desktopRoot, rootID,
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"<USER_REQUEST>\nContent of persona-context:///workspace.txt:\n<persona-context>\nWorking directory: `+repoDir+`\n</persona-context>\n\nFix local desktop cwd and untitled issues\n</USER_REQUEST>"}`+"\n"+
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","model":"gemini-4-neon-xhigh","input_tokens":1200,"output_tokens":300,"content":"Working on it."}`+"\n",
	)
	agyTestFile(t, desktopRoot, subID,
		`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-30T04:37:15Z sender=`+rootID+` priority=HIGH content=Verify PR #42 unit tests\n</SYSTEM_MESSAGE>"}`+"\n"+
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","content":"All tests pass."}`+"\n",
	)
	agyTestFile(t, desktopRoot, diskParentID,
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Content of persona-context:///workspace.txt:\n<persona-context>\nWorking directory: `+otherRepoDir+`\n</persona-context>\n\nParent task"}`+"\n",
	)
	agyTestFile(t, desktopRoot, diskOnlySubID,
		`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-30T04:37:15Z sender=`+diskParentID+` priority=HIGH content=Inspect remote deployment health\n</SYSTEM_MESSAGE>"}`+"\n",
	)
	agyTestFile(t, desktopRoot, titledID,
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Should not replace explicit title"}`+"\n",
	)

	n.runtimes = newRuntimeRegistry()
	rt := n.runtimes.add(nil)
	rt.ready = true
	rt.hello.Runtime = agyDesktopRuntimeID
	rt.hello.Agent = agyDesktopRuntimeID
	rt.hello.Name = agyStandIn

	now := time.Now().UTC()
	// Place subID BEFORE rootID to verify parent cwd inheritance works regardless of list order.
	rawRows := []proto.Session{
		{
			SessionID:  agyDesktopPrefix + subID,
			Agent:      agyDesktopRuntimeID,
			AgentLabel: agyStandIn,
			Title:      agyStandIn,
			Cwd:        "",
			Status:     proto.StatusIdle,
			UpdatedAt:  now,
		},
		{
			SessionID:     agyDesktopPrefix + rootID,
			Agent:         agyDesktopRuntimeID,
			AgentLabel:    agyStandIn,
			Title:         agyStandIn,
			Cwd:           "",
			Model:         "gemini-4-neon-xhigh",
			ContextTokens: 1200,
			Status:        proto.StatusDone,
			UpdatedAt:     now,
		},
		{
			SessionID:  agyDesktopPrefix + diskOnlySubID,
			Agent:      agyDesktopRuntimeID,
			AgentLabel: agyDesktopStandIn,
			Title:      agyDesktopStandIn,
			Cwd:        "",
			Status:     proto.StatusIdle,
			UpdatedAt:  now,
		},
		{
			SessionID:  agyDesktopPrefix + noTranscriptID,
			Agent:      agyDesktopRuntimeID,
			AgentLabel: agyStandIn,
			Title:      agyStandIn,
			Cwd:        "",
			LastText:   "Created the watchdog health check service and reported back",
			Status:     proto.StatusUnknown,
			UpdatedAt:  now,
		},
		{
			SessionID:  agyDesktopPrefix + titledID,
			Agent:      agyDesktopRuntimeID,
			AgentLabel: agyStandIn,
			Title:      "Fix Local Extension Installation",
			Cwd:        "/explicit/workspace",
			Status:     proto.StatusIdle,
			UpdatedAt:  now,
		},
		{
			SessionID:   agyDesktopPrefix + manualID,
			Agent:       agyDesktopRuntimeID,
			AgentLabel:  agyStandIn,
			Title:       agyStandIn,
			TitleManual: true,
			TitleSource: proto.TitleSourceManual,
			Cwd:         "/explicit/manual",
			LastText:    "Should not overwrite manual title",
			Status:      proto.StatusIdle,
			UpdatedAt:   now,
		},
	}
	n.runtimes.setSessions(rt, normalizeRuntimeSessions(rt, rawRows))

	byID := map[string]proto.Session{}
	for _, row := range listSessions(t, n) {
		byID[row.SessionID] = row
	}

	// 1. Root session: cwd from workspace.txt, title from first prompt, space filled, context_window resolved.
	rootRow := byID[agyDesktopPrefix+rootID]
	if rootRow.Cwd != repoDir {
		t.Fatalf("root cwd = %q, want %q", rootRow.Cwd, repoDir)
	}
	if rootRow.SpaceID != repoDir || rootRow.SpaceName != "persona" {
		t.Fatalf("root space = (%q, %q), want (%q, %q)", rootRow.SpaceID, rootRow.SpaceName, repoDir, "persona")
	}
	if rootRow.Title != "Fix local desktop cwd and untitled issue…" || rootRow.TitleSource != proto.TitleSourcePrompt {
		t.Fatalf("root title = %q (source %q), want clipped prompt", rootRow.Title, rootRow.TitleSource)
	}

	// 2. Subagent listed before parent: inherits parent cwd from disk/row and gets SYSTEM_MESSAGE task prompt title.
	subRow := byID[agyDesktopPrefix+subID]
	if subRow.Cwd != repoDir {
		t.Fatalf("subagent cwd = %q, want inherited %q", subRow.Cwd, repoDir)
	}
	if subRow.Title != "Verify PR #42 unit tests" || subRow.TitleSource != proto.TitleSourcePrompt {
		t.Fatalf("subagent title = %q (source %q), want %q", subRow.Title, subRow.TitleSource, "Verify PR #42 unit tests")
	}

	// 3. Subagent whose parent is not in the active runtime list: inherits parent cwd from parent brain on disk.
	diskSubRow := byID[agyDesktopPrefix+diskOnlySubID]
	if diskSubRow.Cwd != otherRepoDir {
		t.Fatalf("disk-parent subagent cwd = %q, want %q", diskSubRow.Cwd, otherRepoDir)
	}
	if diskSubRow.Title != "Inspect remote deployment health" || diskSubRow.TitleSource != proto.TitleSourcePrompt {
		t.Fatalf("disk-parent subagent title = %q (source %q)", diskSubRow.Title, diskSubRow.TitleSource)
	}

	// 4. Transcript-absent row: falls back to home for cwd and LastText for stand-in title.
	noTransRow := byID[agyDesktopPrefix+noTranscriptID]
	if noTransRow.Cwd != n.home {
		t.Fatalf("no-transcript cwd = %q, want home %q", noTransRow.Cwd, n.home)
	}
	if noTransRow.Title != "Created the watchdog health check servic…" || noTransRow.TitleSource != proto.TitleSourcePrompt {
		t.Fatalf("no-transcript title = %q (source %q)", noTransRow.Title, noTransRow.TitleSource)
	}

	// 5. Explicit non-stand-in title and explicit cwd are preserved untouched.
	titledRow := byID[agyDesktopPrefix+titledID]
	if titledRow.Title != "Fix Local Extension Installation" || titledRow.Cwd != "/explicit/workspace" || titledRow.TitleSource == proto.TitleSourcePrompt {
		t.Fatalf("titled row mutated unexpectedly: %+v", titledRow)
	}

	// 6. Manual title is never overwritten even if equal to stand-in text.
	manualRow := byID[agyDesktopPrefix+manualID]
	if manualRow.Title != agyStandIn || !manualRow.TitleManual || manualRow.TitleSource != proto.TitleSourceManual {
		t.Fatalf("manual title mutated unexpectedly: %+v", manualRow)
	}
}

func TestAgyDesktopScopedNodeDoesNotFallbackToHome(t *testing.T) {
	n, _ := testNode(t)
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", t.TempDir())
	scopedDir := filepath.Join(n.home, "scoped-project")
	n.sessionScope = &nodeSessionScope{dir: scopedDir}

	n.runtimes = newRuntimeRegistry()
	rt := n.runtimes.add(nil)
	rt.ready = true
	rt.hello.Runtime = agyDesktopRuntimeID
	rt.hello.Agent = agyDesktopRuntimeID
	rt.hello.Name = agyStandIn

	n.runtimes.setSessions(rt, normalizeRuntimeSessions(rt, []proto.Session{{
		SessionID:  agyDesktopPrefix + "88888888-9999-4aaa-8bbb-cccccccccccc",
		Agent:      agyDesktopRuntimeID,
		AgentLabel: agyStandIn,
		Title:      agyStandIn,
		Cwd:        "",
		Status:     proto.StatusIdle,
		UpdatedAt:  time.Now().UTC(),
	}}))

	if rows := listSessions(t, n); len(rows) != 0 {
		t.Fatalf("scoped node leaked out-of-scope empty-cwd desktop row: %+v", rows)
	}
}

func TestAgyDesktopEnrichReadsAntigravityIDERoot(t *testing.T) {
	n, _ := testNode(t)
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", "")
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", t.TempDir())

	ideRoot := filepath.Join(n.home, ".gemini", "antigravity-ide")
	rootID := "99991111-2222-4333-8444-555566667777"
	diskParentID := "99992222-3333-4444-8555-666677778888"
	diskOnlySubID := "99993333-4444-4555-8666-777788889999"

	repoDir := filepath.Join(n.home, "repos", "ide-workspace")
	parentRepoDir := filepath.Join(n.home, "repos", "ide-parent")

	// An empty brain directory under ~/.gemini/antigravity must not shadow a real transcript under ~/.gemini/antigravity-ide.
	if err := os.MkdirAll(filepath.Join(n.home, ".gemini", "antigravity", "brain", rootID), 0o755); err != nil {
		t.Fatal(err)
	}

	agyTestFile(t, ideRoot, rootID,
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"<USER_REQUEST>\nContent of persona-context:///workspace.txt:\n<persona-context>\nWorking directory: `+repoDir+`\n</persona-context>\n\nDebug Antigravity IDE reconnect\n</USER_REQUEST>"}`+"\n"+
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","model":"gemini-4-neon-xhigh","input_tokens":1200,"output_tokens":300,"content":"Checking reconnect flow."}`+"\n",
	)
	agyTestFile(t, ideRoot, diskParentID,
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Content of persona-context:///workspace.txt:\n<persona-context>\nWorking directory: `+parentRepoDir+`\n</persona-context>\n\nParent IDE task"}`+"\n",
	)
	agyTestFile(t, ideRoot, diskOnlySubID,
		`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-30T04:37:15Z sender=`+diskParentID+` priority=HIGH content=Verify IDE subagent logs\n</SYSTEM_MESSAGE>"}`+"\n",
	)

	n.runtimes = newRuntimeRegistry()
	rt := n.runtimes.add(nil)
	rt.ready = true
	rt.hello.Runtime = agyDesktopRuntimeID
	rt.hello.Agent = agyDesktopRuntimeID
	rt.hello.Name = agyStandIn

	n.runtimes.setSessions(rt, normalizeRuntimeSessions(rt, []proto.Session{
		{
			SessionID:     agyDesktopPrefix + rootID,
			Agent:         agyDesktopRuntimeID,
			AgentLabel:    agyStandIn,
			Title:         agyStandIn,
			Cwd:           "",
			Model:         "gemini-4-neon-xhigh",
			ContextTokens: 1200,
			Status:        proto.StatusDone,
		},
		{
			SessionID:  agyDesktopPrefix + diskOnlySubID,
			Agent:      agyDesktopRuntimeID,
			AgentLabel: agyDesktopStandIn,
			Title:      agyDesktopStandIn,
			Cwd:        "",
			Status:     proto.StatusIdle,
			UpdatedAt:  time.Now().UTC(),
		},
	}))

	byID := map[string]proto.Session{}
	for _, row := range listSessions(t, n) {
		byID[row.SessionID] = row
	}

	rootRow := byID[agyDesktopPrefix+rootID]
	if rootRow.Cwd != repoDir {
		t.Fatalf("IDE root cwd = %q, want %q", rootRow.Cwd, repoDir)
	}
	if rootRow.SpaceID != repoDir || rootRow.SpaceName != "ide-workspace" {
		t.Fatalf("IDE root space = (%q, %q), want (%q, %q)", rootRow.SpaceID, rootRow.SpaceName, repoDir, "ide-workspace")
	}
	if rootRow.Title != "Debug Antigravity IDE reconnect" || rootRow.TitleSource != proto.TitleSourcePrompt {
		t.Fatalf("IDE root title = %q (source %q), want %q", rootRow.Title, rootRow.TitleSource, "Debug Antigravity IDE reconnect")
	}
	if rootRow.UpdatedAt.IsZero() {
		t.Fatalf("IDE root UpdatedAt was not backfilled from transcript mtime")
	}

	subRow := byID[agyDesktopPrefix+diskOnlySubID]
	if subRow.Cwd != parentRepoDir {
		t.Fatalf("IDE disk-parent subagent cwd = %q, want %q", subRow.Cwd, parentRepoDir)
	}
	if subRow.Title != "Verify IDE subagent logs" || subRow.TitleSource != proto.TitleSourcePrompt {
		t.Fatalf("IDE disk-parent subagent title = %q (source %q), want %q", subRow.Title, subRow.TitleSource, "Verify IDE subagent logs")
	}
}
