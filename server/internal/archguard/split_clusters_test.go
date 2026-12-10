package archguard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A cluster that moved out of a big package (#7891) stays out. Each row is one moved cluster: the old package's directory,
// the subpackage it went to, the file-name prefixes the cluster's files had, and the names it had in the old package
// when they are not the ones the subpackage exports (a rule that moved into a core under its domain's own name). The
// old package may not get such a file back (test files may stay), and may not declare again the names the row lists,
// or, when it lists none, a name the subpackage exports. The subpackage's own size is not limited, and neither is the old package's: only the
// moved parts must not flow back. Add a row in every PR that moves a cluster; never remove one.
var movedClusters = []struct {
	oldPkg, subPkg string
	filePrefixes   []string
	names          []string
}{
	{"node", "node/clipshare", []string{"clipshare"}, nil},
	{"node", "modules/phone-extra/nodeiphone", []string{"iphone"}, nil}, // moved on into the phone-extra module (#14258)
	{"node", "node/nodekit", nil, nil},                                  // helpers shared by the clusters: no file prefix, names only
	{"assistant", "assistant/chatsearch", []string{"search_text"}, nil},
	{"assistant", "assistant/saved", []string{"saved_"}, nil},
	{"assistant", "modules/knowledge-history/kbhistory", []string{"kb_history"}, nil}, // moved on into the history import module (#14407, #16266)
	{"assistant", "assistant/archiverecovery", []string{"kb_archive_recovery"}, nil},
	{"assistant", "assistant/kbsent", []string{"kb_sent"}, nil}, // into the knowledge-ui module, now knowledge-history (#14407), back to the core as its own package (#16266)
	{"db", "assistant/repositorystore", []string{"todo_repositories", "workspace_naming", "task_workspaces"}, nil},
	// The needs-you rules (#15250): fleetcount.AgentsNeedsYou decides them, fleetcountadapt renders them, fleetview
	// writes the text they share with the working rows. agentKey and keyOf stay with foldSidesIn until it moves too.
	{"assistant", "assistant/fleetcount", nil, []string{"needer", "needsYou", "waitingSince", "liveCounts", "cardStands",
		"supervisorHeldCard", "supervisorHeldOnly"}},
	{"assistant", "assistant/fleetcount/fleetcountadapt", nil, []string{"needItem", "linkItem"}},
	{"assistant", "assistant/fleetview", nil, []string{"agentTitle", "agentPlace", "interactionDetail", "unixSeconds"}},
	// The knowledge base as the first component on platform.Base (#22547): kb.go, kb_* and its two service files. Each
	// name is a prefix, so kb.go and the service files are listed by their own names, not only by the kb_ prefix.
	{"assistant", "assistant/knowledge", []string{"kb_", "kb.go", "kbhistory_service", "kbrecovery_service"}, nil},
	// The models component (#23574): the models and launcher clusters, the model execution and the launch catalog.
	// The files of those clusters that stay in the root (the model tools, the sources' model, models_wire.go) match
	// none of these prefixes.
	{"assistant", "assistant/models", []string{"candidate_", "execution_", "keyrotate", "launch_catalog", "launcher_balance",
		"launcher_fit", "launcher_health", "launcher_kind", "launcher_mainchat", "launcher_model_", "launcher_modes",
		"launcher_purpose", "launcher_repair", "launcher_replacement", "launcher_secrets", "launcher_speed",
		"model_candidates", "model_pick", "model_probe", "model_profiles", "model_rpc", "model_schema", "model_usage",
		"models.go", "models_api_", "models_apply", "models_assign", "models_catalog", "models_check", "models_custom",
		"models_desktop", "models_discover_", "models_edit", "models_external", "models_hub", "models_import",
		"models_launchers", "models_main_", "models_presets", "models_probe", "models_quota", "models_resolve",
		"models_room", "models_routes", "models_run", "models_tier_", "models_via", "capacity.go", "compatibility.go",
		"profile_trial", "purpose_circuit", "schedule_view_memo", "switch_level", "tier_pick"}, nil},
	// The views component (#23800): the cards, the pages and the timeline's highlights and importance judge. The pages'
	// routines went to assistant/pageroutine (the row below); views_wire.go stays in the root and matches none of these
	// prefixes.
	{"assistant", "assistant/views", []string{"pages_actions", "pages_alert", "pages_events", "pages_from_view",
		"pages_history", "pages_overview", "pages_patch", "pages_tool", "pages_ui", "pages_watch_ui", "timeline_highlights",
		"timeline_importance", "view_actions", "views.go", "views_inline"}, nil},
	// The schedule component (#23799): the scheduler, its tasks, runs and delayed waits, a task's execution, delivery,
	// grant and consent, quiet runs, streaks, failure notices and the linked to-do's assessment. The schedule_ files
	// that stay in the root (schedule_direction_todos.go, schedule_ready.go, schedule_round_overlap.go,
	// schedule_todo_evidence.go, schedule_wire.go) match none of these prefixes; the briefing, north-star,
	// availability and health files that stay too are named in scripts/assistant_extract/schedule.map.
	{"assistant", "assistant/schedule", []string{"schedule.go", "schedule_briefing_preflight", "schedule_cas",
		"schedule_check", "schedule_consent", "schedule_cron", "schedule_delivery", "schedule_dispatch", "schedule_execution",
		"schedule_failure_notices", "schedule_grant", "schedule_input", "schedule_limit_retry", "schedule_model",
		"schedule_push", "schedule_quiet", "schedule_skip_next", "schedule_space", "schedule_state", "schedule_streak",
		"schedule_tier", "schedule_todo.go", "schedule_wake_on", "delayed_waits"}, nil},
	// The availability component (#24055): the owner's wait for a reply, what the rounds are spent on, the queue
	// waits, who answers the cards and what supervision costs. availability_wire.go is the root's side of that
	// boundary (the acceptance book's answered cards, the open to-dos, the queued conversations, the window's work
	// events and the rounds the manager saw) and matches neither of these names.
	{"assistant", "assistant/availability", []string{"availability.go", "availability_supervision.go"}, nil},
	// The outbound text checks: the @mention parsing and validation of a message_send, the display sanitizing and the
	// size limits, a library with no Host. outbound_privacy.go stays in the root with the privacy screen's setting
	// and model check; only its text rule moved.
	{"assistant", "assistant/outboundtext", []string{"outbound_mentions"}, nil},
	// The translation component (#7891): short texts, a mail by reference and a reply block by block.
	// inboxtranslate_wire.go is the root's side of that boundary (the inbox's background pass and the translations its
	// items keep) and matches no prefix here.
	{"assistant", "assistant/inboxtranslate", []string{"inbox_translate"}, nil},
	// Durable conversation history (#7891): the reads answered from the database, the stores, the sweep, the archived
	// generation's repair and the routes. durablehistory_wire.go is the root's side (the Host, the forwarders the rest
	// of the package reads it by, the page meta and the loop that also runs the logical sweeps) and matches no prefix.
	{"assistant", "assistant/durablehistory", []string{"conversation_history"}, nil},
	// Urgent calls (#7891): the settings and their routes, the urgent_call tool and its gates, the ring, the phones'
	// reports and the loop that rings again and reminds. urgent_call_rules.go (the owner's "what counts as urgent"
	// list in persona_settings, built from the settings tool's types) and urgentcall_wire.go stay in the root and
	// match none of these names.
	{"assistant", "assistant/urgentcall", []string{"urgent_call.go", "urgent_call_loop", "urgent_call_tool"}, nil},
	// The agent naming component (#7891): the background pass, a requested name, the agent_autoname tool and its
	// receipt, a desktop start's name and the ledger. agent_naming_settings.go (the settings' bounds) and
	// agentnaming_wire.go are the root's side of that boundary and match none of these prefixes. Neither does a new
	// root agent_naming_<x>.go: no prefix keeps it out while agent_naming_settings.go shares the stem, so only a name
	// the component exports, declared again in the root, fails here.
	{"assistant", "assistant/agentnaming", []string{"agent_naming.go", "agent_naming_receipt", "agent_naming_request",
		"agent_naming_tool", "desktop_start_naming"}, nil},
	// The owner style component (#7891): the owner's own words as style samples for a reply draft and the outbound
	// tone adaptation. ownerstyle_wire.go is the root's side (the Host over the inbox's visibility rules and config)
	// and matches neither prefix; the root's integration tests of both keep their files' names.
	{"assistant", "assistant/ownerstyle", []string{"owner_style_samples", "outbound_tone"}, nil},
	// The conversation topics (#7891): the board, its organization after settled turns, its routes and events, the
	// context section, the recovery entry and the list's summaries. The root keeps the topics' reads of the to-do and
	// direction state (conversation_topics_todo_*.go) and topics_wire.go, which match none of these prefixes.
	{"assistant", "assistant/topics", []string{"conversation_topics.go", "conversation_topics_context",
		"conversation_topics_evidence", "conversation_topics_list", "conversation_topics_routes",
		"conversation_topics_worker"}, nil},
	// Logical history (#7891): a logical conversation's history read across its segments, and the branches a rewind
	// or an edit leaves. logicalhistory_wire.go is the root's side (the Host and the forwarders the files of #19908's
	// lane and the conversation topics still read it by) and matches neither of these prefixes.
	{"assistant", "assistant/logicalhistory", []string{"logical_history", "conversation_branches"}, nil},
	// The managed rulebooks (#7891): the rulebooks' and factbooks' settings, the extensions' managed calls, the
	// rulebook_read tool, the rendering and the copies on computers. leader_rulebooks.go (a leader's rulebooks in its
	// context) and rulebooks_wire.go stay in the root and match none of these prefixes.
	{"assistant", "assistant/rulebooks", []string{"rulebook_", "rulebooks.go", "rulebooks_rpc"}, nil},
	// The conversation switch book (#7891): the conversations_switch tool and routes, the durable batches of logical
	// switches, restore and cancel, the wake, and the marks the automatic batches carry. convswitch_wire.go is the
	// root's side of that boundary, and the automatic batches that stay in the root (limit_fallback.go,
	// machine_fallback.go, models_lark_agent_existing.go; the idle rotation is assistant/autofresh's) match no prefix;
	// the root's conversations_switch_*_test.go integration tests are tests, which this check does not read.
	{"assistant", "assistant/convswitch", []string{"conversations_switch"}, nil},
	// The chat search index (#7891): the index, its sweep and reads, the dropped conversations' rows and the search
	// route. The root keeps search_reindex.go (emptying the index from the command line) and
	// searchindex_wire.go, which match none of these prefixes; the root's integration tests keep their files' names.
	{"assistant", "assistant/searchindex", []string{"search_deleted", "search_index", "search_routes"}, nil},
	// The main conversation's readiness (#7891): its steps, the probe and its target, the evidence of a reply, the
	// record and its routes. readiness_wire.go (the Host, the main conversation as its machine lists it, and the
	// forwarders profile.go and spawned.go call) is the root's side and matches none of these prefixes; the root's
	// integration tests keep their files' names.
	{"assistant", "assistant/readiness", []string{"readiness.go", "readiness_probe_target", "readiness_success"}, nil},
	// The external sources (#7891): the bindings, their policies, routes and tools, the write's durable approval, and
	// the watch rules with their tool and routes. externalsources_wire.go is the root's side, and the Inbox's delivery
	// of a watch's matches (inbox_external_watch.go) stays in the root; neither matches these prefixes.
	{"assistant", "assistant/externalsources", []string{"external_sources.go", "external_sources_durable",
		"external_sources_tools", "external_watch_tools", "external_watches_routes"}, nil},
	// The north star (#7891): what the manager records for it, the readout, its route, the briefing's opening lines
	// and the north-star command. The weekly readout (north_star_weekly.go), which counts the to-do, task and
	// supervise records in their own types, and northstar_wire.go are the root's side and match neither prefix.
	{"assistant", "assistant/northstar", []string{"north_star.go", "north_star_cli"}, nil},
	// The kept owner messages (#7891): an owner's message the hub could not hand a conversation, saved, sent once the
	// conversation can start, looked for when its first attempt's outcome is unknown, and its retry and drop routes.
	// undelivered_wire.go is the root's side (the Host, the shared lock and the forwarders) and matches no prefix.
	{"assistant", "assistant/undelivered", []string{"undelivered.go"}, nil},
	// The notifications log (#7891): the durable log of notify_user's and the scheduled tasks' pushes, the scheduled
	// runs merged into it, the owner's handled state, the hub's late delivery failures and the two routes.
	// notifylog_wire.go (the book's lock and records, the entry the root's writers fill, the Host) and the delivery
	// follow-ups, owner quotes and snapshot read that share the book match no prefix; the root's integration tests
	// keep their files' names.
	{"assistant", "assistant/notifylog", []string{"notifications_log"}, nil},
	// A conversation feed's pages and what an extension's token is shown of it (#7891): the window, the cursor and the
	// open cards of a read, and the scope of the conversations, a feed, its items, plans, digests and task cards.
	// feed_wire.go (the Host, the clear window and the feed as the apps read it, and the forwarders tasks.go and
	// profile.go call) is the root's side and matches neither prefix; the root's integration tests keep their files'
	// names.
	{"assistant", "assistant/feed", []string{"feed_scope", "feed_pagination"}, nil},
	// The fleet's live content (#7891): the Live Activity's content and the island's numbers, Persona Link's "Needs
	// you" summary and the counts view's fill of the same agents. fleetlive_wire.go (the Host, the book of the counts
	// view and the trays, and the forwarders task_close_work.go and fleet_sessions.go call) and fleet_snapshot.go (the
	// session lists' report) stay in the root and match neither prefix; the root's integration tests keep their names.
	{"assistant", "assistant/fleetlive", []string{"fleet_live", "fleet_attention"}, nil},
	// The knowledge component's second move (#7891): the knowledge history import's layer, its tools and the module's
	// host, and the remote knowledge folders' tools. knowledge_wire.go (the Host, with the day marks and the import's
	// notice the root answers) matches neither prefix; the root's integration tests keep their files' names.
	{"assistant", "assistant/knowledge", []string{"knowledge_ui", "knowledge_folders"}, nil},
	// The durable prepared approvals (#7891, #21461): a prepared card's durable descriptor, its executors by family, the
	// claim, a card's end, the restart's read, rehydration and fail-closed reconcile. approvaldurable_wire.go (the Host,
	// the fleet's side of a restored card and the root's own families' executors) is the root's side and matches no
	// prefix; the root's restart tests keep their files' names.
	{"assistant", "assistant/approvaldurable", []string{"approval_durable"}, nil},
	// The Inbox's chat visibility boundary on the model's tool calls (#7891): which source a chat tool reads, the veto
	// before an Inbox conversation's call and the filter on a global search's or chat list's result. inbox_visibility.go
	// (the Host, and the Inbox's side of the boundary, which reads and writes the Inbox's book under its lock) stays in
	// the root and matches neither prefix; the root's integration tests keep their files' names.
	{"assistant", "assistant/inboxvisibility", []string{"inbox_visibility_tools", "inbox_visibility_results"}, nil},
	// The memory dreaming (#7891): the loop that settles the runs a restart left open and runs the preferences and the
	// style passes, and the review routes of the runs and the proposals. memorydream_wire.go (the Host, the two privacy
	// gates, the settings switch and the forwarders service_run.go, profile.go and settings_tool.go call) is the
	// root's side and matches no prefix; the root's integration tests keep their files' names. The names are the
	// set's own in the root: the component exports Store and Snapshot, which the root also declares (the platform's
	// Store, the hub's Snapshot).
	{"assistant", "assistant/memorydream", []string{"memory_dream"}, []string{
		"memoryDreamProgress", "memoryDreamRun", "memoryDreamChange", "memoryDreamSource", "memoryDreamKind",
		"memoryDreamState", "memoryDreamReason", "memoryDreamWriteState", "memoryDreamKey", "dreamStyle",
		"dreamNoChange", "dreamChanged", "dreamFailed", "dreamModel", "dreamMemory", "dreamInterrupted",
		"dreamWriteUndone", "dreamWriteConflict", "dreamWriteMissing", "dreamBinding", "newDreamBinding", "dreamHost",
		"memoryDreamStyleKey", "memoryDreamStyleTimeout", "memoryDreamStyleInterval", "memoryDreamStyleMinEdits",
		"memoryDreamStyleMaxEntities", "memoryDreamStyleMaxDiffs", "memoryDreamStyleMaxPages",
		"memoryDreamStyleMaxWatermarks", "memoryDreamStyleLookbackDays", "memoryDreamSentStore",
		"memoryDreamStyleProgress", "memoryDreamStyleEntityState", "dreamStyleEditRow", "dreamStyleEntityRef",
		"dreamStyleCandidate", "dreamBoundaryBucket", "parseDreamStyleEditRow", "extractDreamStyleTarget",
		"isDreamStyleNoisePayload", "cleanDreamStyleDiffSide", "cleanDreamStyleDiffPair", "resolveDreamStyleEntity",
		"expandDreamStylePeopleSiblingsStrict", "verifyDreamStyleProposalRecord", "listMemoryDreamProposals",
		"approveMemoryDreamProposal", "rejectMemoryDreamProposal", "dreamStyleCheckpointKey", "dreamStyleMaxEntities"}},
	// The main conversation's silent-round unread cache (#7891): the cache, the bounded scan of the conversation's tail
	// off the node's read loop, and the main row's decoration from a verdict. convattention_wire.go (the Host, the
	// accessor and the scan's page bound under the name supervise_owner_result.go reads) and conversation_fanout.go stay
	// in the root and match no prefix here; the root's integration tests keep their files' names.
	{"assistant", "assistant/convattention", []string{"conversation_attention"}, nil},
	// The idle fresh_segment rotation (#7891): the minute loop and its sweep, the fences, the segment probe, the
	// automatic switch batch, what a settled batch leaves and the last rotation's receipt. autofresh_wire.go (the Host,
	// the policy read from the settings and the manager's config, and the loop's forwarder) and
	// auto_fresh_segment_settings.go stay in the root and match no prefix; the root's integration tests keep their
	// files' names.
	{"assistant", "assistant/autofresh", []string{"auto_fresh_segment.go"}, nil},
	// The independent session review (#7891, #1808): the book, its two routes, the tick, the reviewer's turn end and
	// the result card's Send and Dismiss. sessionreview_wire.go (the Host, the two reads of the fleet's book that hold
	// its locks, and the forwarders supervise_autoreview.go, supervise_signals.go, fleet_events.go, fleet_ix.go,
	// tools.go and service.go call) is the root's side and matches no prefix; the root's integration tests keep their
	// files' names.
	{"assistant", "assistant/sessionreview", []string{"agents_session_review"}, nil},
	// A dashboard page's bound routine (#7891, #13020): the routine following its page, the data grant a routine's run
	// gets for its own page, the run's header and skip checks, and the routine's rule in the owner's words.
	// pageroutine_wire.go (the Host, the origin book's read and the forwarders orchestration_policy.go, tools.go,
	// tool_loading.go and four other root files call) matches no prefix; the root's integration tests keep their files'
	// names.
	{"assistant", "assistant/pageroutine", []string{"pages_routine"}, nil},
	// The Core Task's record tools (#7891; step 1 of the move plan on #19908): task_gates, task_links, task_decisions
	// and task_external_run. records_wire.go (the Host and the forwarders that task_tools.go, which #19908's lane owns,
	// calls) is the root's side and matches no prefix; the rest of the Core Task's reads, writes, links and stages
	// (task_reads.go, task_writes.go, task_links.go, task_stages.go, task_stage_kind.go) stays in the root.
	{"assistant", "assistant/task/records", []string{"task_tool_records"}, nil},
	// Tell Health (#7891, #14714): the receipt route, the training chat's pointer and the single worker that delivers
	// the sentences in order. healthtell_wire.go (the Host, the failure push with its card source and the routes'
	// forwarder service.go calls) matches no prefix, and health_layer.go and health_deep.go (the Health module's
	// adapter) stay in the root; the root's integration tests keep their files' names.
	{"assistant", "assistant/healthtell", []string{"health_tell"}, nil},
	// The development update (#7891): the loop with which a manager that runs on its own follows its node's
	// development build and stages its manager program, a leaf package with no Host; main.go calls devupdate.Follow.
	{"assistant", "assistant/devupdate", []string{"development_update"}, nil},
	// The entity graph (#7891): the peer resources and links with the parent links' cycle check, the routes under
	// /api/v1/entities/ and the links a session start asks for. entitylinks_wire.go (the Host, with the session lists'
	// rule for hiding a session, and the forwarders service.go and bus.go call) matches no prefix; the root's
	// integration tests keep their file's name.
	{"assistant", "assistant/entitylinks", []string{"entity_links"}, nil},
}

const clusterHint = "put the code in the subpackage instead (docs/server/architecture.md, tracking issue #7891)"

// componentNames are what every component of the assistant (#22547) exports under the same names as the old package's
// own Service: its constructor and what it is built with. The old package declaring them is not the cluster coming
// back.
var componentNames = []string{"New", "Options"}

func TestMovedClustersStayOut(t *testing.T) {
	for _, c := range movedClusters {
		oldDir := filepath.FromSlash(c.oldPkg)
		files, err := filepath.Glob(filepath.Join("..", oldDir, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("no files in %s: %v", c.oldPkg, err)
		}
		declared := map[string]string{} // top-level name of the old package -> file
		for _, f := range files {
			base := filepath.Base(f)
			if strings.HasSuffix(base, "_test.go") {
				continue
			}
			for _, p := range c.filePrefixes {
				if strings.HasPrefix(base, p) {
					t.Errorf("internal/%s/%s is back: its %q cluster lives in internal/%s; %s", c.oldPkg, base, p, c.subPkg, clusterHint)
				}
			}
			for _, n := range topLevelNames(t, f, false) {
				declared[n] = base
			}
		}
		for _, n := range c.names {
			if where, ok := declared[n]; ok {
				t.Errorf("internal/%s/%s declares %s again, which moved to internal/%s; %s", c.oldPkg, where, n, c.subPkg, clusterHint)
			}
		}
		if c.names != nil {
			continue
		}
		subFiles, err := filepath.Glob(filepath.Join("..", filepath.FromSlash(c.subPkg), "*.go"))
		if err != nil || len(subFiles) == 0 {
			t.Fatalf("no files in %s: %v", c.subPkg, err)
		}
		for _, f := range subFiles {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			for _, n := range topLevelNames(t, f, true) {
				if where, ok := declared[n]; ok && !slices.Contains(componentNames, n) {
					t.Errorf("internal/%s/%s declares %s again, which internal/%s exports; %s", c.oldPkg, where, n, c.subPkg, clusterHint)
				}
			}
		}
	}
}

// topLevelNames lists a file's package-level types, functions, constants and variables (no methods); only the exported ones when exported is set.
func topLevelNames(t *testing.T, path string, exported bool) []string {
	t.Helper()
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	f, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	add := func(id *ast.Ident) {
		if id.Name != "_" && id.Name != "init" && (!exported || id.IsExported()) && !slices.Contains(out, id.Name) {
			out = append(out, id.Name)
		}
	}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil {
				add(d.Name)
			}
		case *ast.GenDecl:
			for _, s := range d.Specs {
				switch s := s.(type) {
				case *ast.TypeSpec:
					add(s.Name)
				case *ast.ValueSpec:
					for _, n := range s.Names {
						add(n)
					}
				}
			}
		}
	}
	return out
}
