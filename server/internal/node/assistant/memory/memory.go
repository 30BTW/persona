// Package memory owns the assistant's one auto-memory directory: the merge of the other Claude profiles' copies,
// the Memory page's list/read/write/edit/delete operations, dreaming and the merge run reports. The merge state
// (already-seen notes and the retry window) and its mutex are private to Owner; the node root only holds the owner
// and supplies the narrow Host facts the directory layout, logging and session predicates need.
//
//persona:layer library
package memory

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/workspace"
)

// The assistant's memory is Claude Code's auto-memory for its directory: one Markdown file per fact under
// ~/.claude/projects/<encoded cwd>/memory, indexed by MEMORY.md. The app lists, edits and deletes the files. On a
// Codex launcher the assistant reads and writes the same directory (codexMemoryPrompt), and a Claude conversation in
// any profile is told to (autoMemoryDirectory, merge.go), so it is one memory either way.

// Host is the narrow set of node-root facts the memory owner needs. The root owns the directory discovery and the
// session predicates; the owner never imports the root package.
type Host interface {
	// DefaultClaudeDir is the node's own Claude Code config directory (~/.claude, or the isolated session scope).
	DefaultClaudeDir() string
	// ProjectDirs are the projects directories of every config directory this node lists, deduplicated.
	ProjectDirs() []string
	// DataDir is the node data directory (~/.persona); empty for a node with no data directory.
	DataDir() string
	// HomeDir is the user home the data directory falls back to.
	HomeDir() string
	// Logf writes a node log line; a nil logger is the host's responsibility to omit.
	Logf(format string, args ...any)
	// OneMemory reports whether cwd is the assistant's own directory, whose memory is one across profiles.
	OneMemory(cwd string) bool
	// ConversationBlocked reports whether a conversation id must keep Claude Code's own or disabled auto memory
	// (a guest or meeting room, an Inbox AI twin, a visitor, or the owner switch turned memory off).
	ConversationBlocked(id, cwd string) bool
}

// Owner is the single private owner of the assistant memory merge state and all memory rules. Its zero value is not
// usable; construct it with New.
type Owner struct {
	host Host

	mu     sync.Mutex
	merged map[string]map[string]bool
	retry  map[string]time.Time
}

// New builds the memory owner over the node facts in host.
func New(host Host) *Owner {
	return &Owner{host: host}
}

// MemoryFile is the JSON wire record for one memory file. The card projection engine lives in node/localext and uses
// an unexported-field alias of the same shape; this is the manager-facing record the assistant.memory route returns.
type MemoryFile struct {
	Name      string    `json:"name"` // file name, e.g. "lark-access.md"
	Content   string    `json:"content"`
	UpdatedAt time.Time `json:"updated_at"`
	// CreatedAt is when the file was made, where the file system keeps it (fileBirth); absent otherwise.
	CreatedAt *time.Time                `json:"created_at,omitempty"`
	Card      *assistantwire.MemoryCard `json:"card,omitempty"`
	regular   bool
}

var memoryNameRe = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9._-]{0,100}\.md$`)

// ValidName reports whether name is an allowed memory file name.
func ValidName(name string) bool { return memoryNameRe.MatchString(name) }

// Dir is the memory directory for cwd without merging other profiles' copies. The assistant's own directory has one,
// whichever Claude profile a conversation runs in: the project's memory in the node's default config directory, a
// fixed place that does not depend on which directories exist (#9440). Any other directory (the Health space) keeps
// where Claude Code puts it: the first config directory that has the project.
func (o *Owner) Dir(cwd string) string {
	key := localext.MemoryKey(cwd)
	if o.host.OneMemory(cwd) {
		return filepath.Join(o.host.DefaultClaudeDir(), "projects", key, "memory")
	}
	dirs := o.host.ProjectDirs()
	for _, p := range dirs { // the config directory the assistant's claude actually writes to
		if _, err := os.Stat(filepath.Join(p, key)); err == nil {
			return filepath.Join(p, key, "memory")
		}
	}
	if len(dirs) == 0 {
		return filepath.Join(o.host.DefaultClaudeDir(), "projects", key, "memory")
	}
	return filepath.Join(dirs[0], key, "memory")
}

// Handle runs one assistant.memory operation. It holds the merge lock for the whole call, as before the move.
func (o *Owner) Handle(a localext.MemoryOp) (any, error) {
	if a.Cwd == "" || !identity.IsAssistantDir(filepath.Clean(a.Cwd)) {
		return nil, errors.New("memory is only available for the assistant directory")
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if a.Op == "delete" && a.PurgeID != "" {
		dir, key := o.Dir(a.Cwd), localext.MemoryKey(a.Cwd)
		return localext.PurgeMemoryFile(a, append([]string{dir}, o.copies(key, dir)...), o.mergeRoot(key), o.dreamReceiptsDir(a.Cwd))
	}
	dir := o.mergedDirLocked(a.Cwd) // the other profiles' copies are in before anything reads it
	switch a.Op {
	case "merges":
		return map[string]any{"runs": o.merges(a.Cwd, a.After), "dir": dir}, nil
	case "list":
		selected, err := localext.List(dir, a.Names)
		if err != nil {
			return nil, err
		}
		files := []MemoryFile{}
		for _, selectedFile := range selected {
			name, content, info := selectedFile.Name(), selectedFile.Content(), selectedFile.Info()
			f := MemoryFile{Name: name, Content: content}
			if info != nil {
				f.regular = info.Mode().IsRegular()
				f.UpdatedAt = info.ModTime().UTC()
				if born, ok := workspace.FileBirth(filepath.Join(dir, name), info); ok {
					f.CreatedAt = &born
				}
			}
			files = append(files, f)
		}
		if a.Cards {
			files = memoryCards(files)
		}
		return map[string]any{"files": files, "dir": dir}, nil
	case "dream-read", "dream-write", "dream-apply", "dream-undo":
		if err := localext.CheckDreamMemoryDir(a.Cwd); err != nil {
			return nil, err
		}
		if a.Op == "dream-apply" || a.Op == "dream-undo" {
			return localext.RunMemoryDreamChange(dir, o.dreamReceiptsDir(a.Cwd), a, time.Now())
		}
		return localext.DreamMemory(dir, a)
	case "write":
		if !memoryNameRe.MatchString(a.Name) {
			return nil, errors.New("bad memory file name")
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		return nodekit.OK(os.WriteFile(filepath.Join(dir, a.Name), []byte(a.Content), 0o600))
	case "edit":
		return editMemoryCard(dir, a.Name, a.Edit)
	case "delete":
		if !memoryNameRe.MatchString(a.Name) || a.Name == memoryIndexName {
			return nil, errors.New("bad memory file name")
		}
		if err := os.Remove(filepath.Join(dir, a.Name)); err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		return nodekit.OK(localext.DropIndexLine(filepath.Join(dir, memoryIndexName), a.Name))
	}
	return nil, errors.New("unknown memory op " + a.Op)
}

// memoryCards projects wire records through the localext card engine and converts the engine records back to this
// package's MemoryFile type.
func memoryCards(files []MemoryFile) []MemoryFile {
	engine := make([]localext.MemoryFile, len(files))
	for i, f := range files {
		engine[i] = localext.NewMemoryFile(f.Name, f.Content, f.UpdatedAt, f.CreatedAt, f.regular)
	}
	projected := localext.MemoryCards(engine)
	out := make([]MemoryFile, len(projected))
	for i, f := range projected {
		out[i] = MemoryFile{Name: f.Name, Content: f.Content, UpdatedAt: f.UpdatedAt, CreatedAt: f.CreatedAt, Card: f.Card}
	}
	return out
}

// editMemoryCard runs the localext card edit engine and returns the wire record the RPC callers assert on.
func editMemoryCard(dir, name string, edit assistantwire.MemoryEdit) (any, error) {
	out, err := localext.EditMemoryCard(dir, name, edit)
	if err != nil {
		return nil, err
	}
	f := out.(localext.MemoryFile)
	return MemoryFile{Name: f.Name, Card: f.Card, UpdatedAt: f.UpdatedAt}, nil
}

func (o *Owner) dreamReceiptsDir(cwd string) string {
	return localext.DreamReceiptsDir(o.host.DataDir(), o.host.HomeDir(), cwd)
}
