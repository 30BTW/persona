package archguard

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The Inbox's item is package assistant/inbox/record's (#43790): the row, how it is listed, and the decisions that need
// that one row only. The compiler already keeps its methods and its runtime-only fields there. These checks keep the
// rest from coming back to the assistant root by name, hold the root's aliases to plain names of the record, and keep
// the record free of locks, storage and the Service.

const inboxAliasFile = "aliases_inbox.go"

// inboxRecordMoved are the root's functions that moved, with their names in package record.
var inboxRecordMoved = map[string]string{
	"clearClosedAgent":             "ClearClosedAgent",
	"conversationOf":               "ConversationOf",
	"currentSuggestion":            "CurrentSuggestion",
	"firstLink":                    "FirstLink",
	"inboxVersion":                 "VersionOf",
	"itemOffers":                   "ItemOffers",
	"itemState":                    "StateOf",
	"legacySuggestion":             "LegacySuggestion",
	"listedChain":                  "ListedChain",
	"listedReplyRoute":             "ListedReplyRoute",
	"listedSuggestionAttempts":     "ListedSuggestionAttempts",
	"mailTargetOf":                 "MailTargetOf",
	"migratedThread":               "MigratedThread",
	"mutesOf":                      "MutesOf",
	"receivedText":                 "ReceivedText",
	"replyPolicyContentVersion":    "ReplyPolicyContentVersion",
	"replyPolicyContextTruncated":  "ReplyPolicyContextTruncated",
	"replyPolicySourceSet":         "ReplyPolicySourceSet",
	"replyPolicySourceUnion":       "ReplyPolicySourceUnion",
	"replySuggestionTargetChanged": "ReplySuggestionTargetChanged",
	"sourceBlocks":                 "SourceBlocks",
	"sourceLink":                   "SourceLink",
	"suggestionAttempt":            "SuggestionAttempt",
	"suggestionOffers":             "SuggestionOffers",
	"suggestionReplyTarget":        "SuggestionReplyTarget",
	"synthesizedChain":             "SynthesizedChain",
	"triagedEntry":                 "TriagedEntry",
}

// inboxRecordForeign are the packages the record does without: it is called under the book's lock, so it takes none,
// waits for nothing and reads and writes no store.
var inboxRecordForeign = []string{
	"context", "database/sql", "net/http", "os", "sync", "sync/atomic",
	"github.com/nwverse/persona/server/internal/db",
	"github.com/nwverse/persona/server/internal/assistant/platform",
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp",
}

// inboxRecordFindings lists what one file of the assistant root does that belongs to package record.
func inboxRecordFindings(name string, f *ast.File) []string {
	var out []string
	for _, d := range f.Decls {
		switch x := d.(type) {
		case *ast.FuncDecl:
			if to := inboxRecordMoved[x.Name.Name]; to != "" && x.Recv == nil {
				out = append(out, fmt.Sprintf("%s declares %s, which is record.%s", name, x.Name.Name, to))
			}
			if name == inboxAliasFile {
				out = append(out, fmt.Sprintf("%s declares func %s: it holds aliases only", name, x.Name.Name))
			}
		case *ast.GenDecl:
			for _, s := range x.Specs {
				alias, doc, plain := "", (*ast.CommentGroup)(nil), false
				var value ast.Expr
				switch y := s.(type) {
				case *ast.TypeSpec:
					alias, doc, value, plain = y.Name.Name, y.Doc, y.Type, y.Assign.IsValid()
					if doc == nil {
						doc = x.Doc
					}
				case *ast.ValueSpec:
					alias, doc = y.Names[0].Name, y.Doc
					if len(y.Names) == 1 && len(y.Values) == 1 && y.Type == nil && x.Tok == token.CONST {
						value, plain = y.Values[0], true
					}
				default:
					continue
				}
				if name != inboxAliasFile {
					if t, ok := s.(*ast.TypeSpec); ok && !t.Assign.IsValid() && inboxRecordTypes[t.Name.Name] {
						out = append(out, fmt.Sprintf("%s declares the type %s, which is package record's", name, alias))
					}
					continue
				}
				if !plain || !isRecordName(value) {
					out = append(out, fmt.Sprintf("%s declares %s, which is no plain name of package record", name, alias))
				} else if doc == nil || !slices.ContainsFunc(doc.List, func(c *ast.Comment) bool { return c.Text == "//go:fix inline" }) {
					out = append(out, fmt.Sprintf("%s declares %s without //go:fix inline", name, alias))
				}
			}
		}
	}
	return out
}

// inboxRecordTypes are the record's types under the names the root had.
var inboxRecordTypes = map[string]bool{
	"InboxAgent":               true,
	"InboxChainEntry":          true,
	"InboxChainLink":           true,
	"InboxItem":                true,
	"InboxMail":                true,
	"InboxParent":              true,
	"InboxRelated":             true,
	"InboxReplyPolicySnapshot": true,
	"InboxSuggestion":          true,
	"InboxSuggestionAttempt":   true,
	"InboxTodoForward":         true,
	"MuteOption":               true,
	"inboxAutoAgentNotify":     true,
	"inboxMailTarget":          true,
	"inboxNote":                true,
	"inboxReplyApproval":       true,
	"inboxTaskEventMark":       true,
}

func isRecordName(e ast.Expr) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, _ := sel.X.(*ast.Ident)
	return pkg != nil && pkg.Name == "record"
}

// inboxRecordOwnFindings lists what a file of package record does that a record does not.
func inboxRecordOwnFindings(name string, f *ast.File) []string {
	var out []string
	for _, imp := range f.Imports {
		if path, _ := strconv.Unquote(imp.Path.Value); slices.Contains(inboxRecordForeign, path) {
			out = append(out, "inbox/record/"+name+" imports "+path)
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		if _, ok := n.(*ast.GoStmt); ok {
			out = append(out, "inbox/record/"+name+" starts a goroutine")
		}
		return true
	})
	return out
}

// inboxOwnerFiles hands each production file of dir (under internal/assistant) to visit.
func inboxOwnerFiles(t *testing.T, dir string, visit func(name string, f *ast.File)) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(serverDir, "internal", "assistant", dir, "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no files in internal/assistant/%s: %v", dir, err)
	}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution|parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		visit(filepath.Base(path), f)
	}
}

func TestInboxRecordStaysWithItsOwner(t *testing.T) {
	const fix = "put it in internal/assistant/inbox/record and name it from there (docs/plans/plan-inbox-vertical-slice.md)"
	inboxOwnerFiles(t, "", func(name string, f *ast.File) {
		for _, finding := range inboxRecordFindings(name, f) {
			t.Errorf("%s: %s", finding, fix)
		}
	})
	declared := map[string]bool{}
	inboxOwnerFiles(t, filepath.Join("inbox", "record"), func(name string, f *ast.File) {
		for _, finding := range inboxRecordOwnFindings(name, f) {
			t.Errorf("%s: a record decides from its one row; the book locks, saves and starts work", finding)
		}
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil {
				declared[fn.Name.Name] = true
			}
		}
	})
	for old, name := range inboxRecordMoved {
		if !declared[name] {
			t.Errorf("inboxRecordMoved says %s is record.%s, which package record does not declare any more: update the list", old, name)
		}
	}
}

func TestInboxRecordComingBackIsFound(t *testing.T) {
	parse := func(name, src string) *ast.File {
		t.Helper()
		f, err := parser.ParseFile(token.NewFileSet(), name, "package p\n"+src, parser.SkipObjectResolution|parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	for _, tc := range []struct{ name, src, want string }{
		{"inbox_events.go", "func currentSuggestion(it *InboxItem) *InboxSuggestion { return nil }", "declares currentSuggestion, which is record.CurrentSuggestion"},
		{"another.go", "type InboxItem struct{ ID string }", "declares the type InboxItem, which is package record's"},
		{inboxAliasFile, "//go:fix inline\ntype InboxItem struct{ ID string }", "declares InboxItem, which is no plain name of package record"},
		{inboxAliasFile, "//go:fix inline\ntype InboxItem = other.InboxItem", "declares InboxItem, which is no plain name of package record"},
		{inboxAliasFile, "type InboxItem = record.InboxItem", "declares InboxItem without //go:fix inline"},
		{inboxAliasFile, "const (\n\tKindMail = record.KindMail\n)", "declares KindMail without //go:fix inline"},
		{inboxAliasFile, "//go:fix inline\nconst KindMail = \"mail\"", "declares KindMail, which is no plain name of package record"},
		{inboxAliasFile, "var mutableTags = record.MutableTags", "declares mutableTags, which is no plain name of package record"},
		{inboxAliasFile, "func open(it *InboxItem) bool { return it.Open() }", "declares func open: it holds aliases only"},
	} {
		if got := inboxRecordFindings(tc.name, parse(tc.name, tc.src)); !strings.Contains(strings.Join(got, "\n"), tc.want) {
			t.Errorf("%s with %q: found %q, want %q", tc.name, tc.src, got, tc.want)
		}
	}
	for name, src := range map[string]string{
		"inbox_book.go":  "type inboxBook struct{ items map[string]*InboxItem }\nfunc (b *inboxBook) currentSuggestion() { record.CurrentSuggestion(nil) }",
		"inbox_mutes.go": "type InboxLark = assistantwire.InboxLark\nconst TierNoise = \"noise\"",
		inboxAliasFile:   "//go:fix inline\ntype inboxNote = record.InboxNote\n\nconst (\n\t//go:fix inline\n\tKindMail = record.KindMail\n)",
	} {
		if got := inboxRecordFindings(name, parse(name, src)); len(got) != 0 {
			t.Errorf("%s with %q: found %q, want nothing", name, src, got)
		}
	}
	for src, want := range map[string]string{
		"import \"sync\"": "imports sync",
		"import \"github.com/nwverse/persona/server/internal/db\"": "imports github.com/nwverse/persona/server/internal/db",
		"func (it *InboxItem) Open() { go save(it) }":              "starts a goroutine",
	} {
		if got := inboxRecordOwnFindings("item.go", parse("item.go", src)); !strings.Contains(strings.Join(got, "\n"), want) {
			t.Errorf("record with %q: found %q, want %q", src, got, want)
		}
	}
	if got := inboxRecordOwnFindings("item.go", parse("item.go", "import \"time\"\nfunc (it *InboxItem) Arrived(now time.Time) {}")); len(got) != 0 {
		t.Errorf("a plain method of the record: found %q, want nothing", got)
	}
}
