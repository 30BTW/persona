package historyadapt

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
)

func stageFile(path string, data []byte) (string, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(0o600)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return tmp, err
}

func writeFileAtomic(path string, data []byte) error {
	tmp, err := stageFile(path, data)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	return os.Rename(tmp, path)
}

var logKeyMu sync.Mutex

// logKey is the key the log hashes chat ids with, made once (32 random bytes, 0600).
func logKey(data string) ([]byte, error) {
	logKeyMu.Lock()
	defer logKeyMu.Unlock()
	path := filepath.Join(historyDir(data), "log.key")
	if raw, err := os.ReadFile(path); err == nil && len(raw) >= 32 {
		return raw, nil
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	tmp, err := stageFile(path, key)
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp)
	linkErr := os.Link(tmp, path)
	if linkErr == nil {
		return key, nil
	}
	if errors.Is(linkErr, fs.ErrExist) {
		if raw, err := os.ReadFile(path); err == nil && len(raw) >= 32 {
			return raw, nil
		}
	}
	if err := os.Rename(tmp, path); err != nil {
		return nil, err
	}
	return key, nil
}

// historyHash is the log's name for a chat: the first 12 hex digits of HMAC-SHA256(key, source/chat).
func historyHash(key []byte, source, chat string) string {
	if chat == "" {
		return ""
	}
	m := hmac.New(sha256.New, key)
	m.Write([]byte(source + "/" + chat))
	return hex.EncodeToString(m.Sum(nil))[:12]
}
