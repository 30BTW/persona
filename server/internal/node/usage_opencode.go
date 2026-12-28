package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/node/agentexec/usageledger"
	usagemeterlocal "github.com/nwverse/persona/server/internal/usagemeter/local"
)

// Database-backed opencode usage state machine lives in usageledger. The root
// keeps only the *Node database-path/SQL environment adapter.

type opencodeNodeEnv struct{ n *Node }

func (e opencodeNodeEnv) SQL(ctx context.Context, query string, into any) error {
	return querySQLite(ctx, e.n.opencodeDB(), query, into)
}

func (e opencodeNodeEnv) FileStamp(path string) string { return fileStamp(path) }

func (e opencodeNodeEnv) Loggerf(format string, args ...any) {
	if e.n.logger != nil {
		e.n.logger.Printf(format, args...)
	}
}

func (n *Node) usageQueries() []usageledger.Query {
	return []usageledger.Query{usageledger.NewOpencodeQuery(n.opencodeDB())}
}

// opencodeDB is opencode's database path; "" for a session-scoped node.
func (n *Node) opencodeDB() string {
	if n.sessionScope != nil {
		return ""
	}
	return usagemeterlocal.OpencodeDB(n.home)
}
