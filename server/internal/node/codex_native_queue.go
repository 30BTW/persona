package node

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type codexNativeQueueEntry struct {
	sync.Mutex
	at    time.Time
	stamp string
	rows  map[string][]string
	err   error
}

var codexNativeQueueCache = struct {
	sync.Mutex
	byHome map[string]*codexNativeQueueEntry
}{byHome: map[string]*codexNativeQueueEntry{}}

// codexNativeQueueQuery is indirected so tests can verify cache hits without spawning sqlite3.
var codexNativeQueueQuery = querySQLite

// Read the native persistent queue once per home per inventory pass, including desktop
// owners without a shared RPC endpoint. No queue editing capability is implied.
// Results are cached by database + WAL file stamp so unchanged queue_*.sqlite files do
// not spawn sqlite3 on every session list refresh.
func codexNativeQueue(home string) (map[string][]string, error) {
	paths, _ := filepath.Glob(filepath.Join(home, "queue_*.sqlite"))
	db, version := "", -1
	for _, path := range paths {
		v, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), "queue_"), ".sqlite"))
		if err == nil && v > version {
			db, version = path, v
		}
	}
	if db == "" {
		codexNativeQueueCache.Lock()
		delete(codexNativeQueueCache.byHome, home)
		codexNativeQueueCache.Unlock()
		return map[string][]string{}, nil
	}

	codexNativeQueueCache.Lock()
	c := codexNativeQueueCache.byHome[home]
	if c == nil {
		c = &codexNativeQueueEntry{}
		codexNativeQueueCache.byHome[home] = c
	}
	codexNativeQueueCache.Unlock()

	c.Lock()
	defer c.Unlock()

	stamp := db + ";" + fileStamp(db) + fileStamp(db+"-wal") + codexSQLiteStamp()
	if stamp == c.stamp && (c.err == nil || time.Since(c.at) < codexAppDBRefresh) {
		return cloneCodexNativeQueue(c.rows), c.err
	}

	c.at, c.stamp = time.Now(), stamp
	out, err := readCodexNativeQueue(db)
	c.err = err
	if err != nil {
		c.rows = nil
		return nil, err
	}
	c.rows = out
	return cloneCodexNativeQueue(out), nil
}

func readCodexNativeQueue(db string) (map[string][]string, error) {
	var rows []struct {
		Thread  string `json:"thread_id"`
		Payload string `json:"payload_json"`
	}
	if err := codexNativeQueueQuery(context.Background(), db, "SELECT thread_id, payload_json FROM queued_items ORDER BY thread_id, queue_order, created_at_ms, id", &rows); err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, row := range rows {
		var payload struct {
			UserInput *struct {
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
					Path string `json:"path"`
				} `json:"content"`
			} `json:"UserInput"`
		}
		if json.Unmarshal([]byte(row.Payload), &payload) != nil || payload.UserInput == nil {
			continue
		}
		var parts []string
		for _, input := range payload.UserInput.Content {
			switch input.Type {
			case "text":
				parts = append(parts, input.Text)
			case "localImage":
				parts = append(parts, "<attached_images>\n"+input.Path+"\n</attached_images>")
			}
		}
		out[row.Thread] = append(out[row.Thread], strings.Join(parts, "\n\n"))
	}
	return out, nil
}

func cloneCodexNativeQueue(in map[string][]string) map[string][]string {
	if in == nil {
		return nil
	}
	out := make(map[string][]string, len(in))
	for k, v := range in {
		out[k] = append([]string(nil), v...)
	}
	return out
}
