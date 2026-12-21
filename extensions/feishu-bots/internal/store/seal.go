package store

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

const sealedPrefix = "sealed:v1:"

// SecretKeyName is the hub-managed secret key declared in permissions.secrets.
const SecretKeyName = "bot_secrets_key"

// SecretProvider abstracts Persona Hub's managed secrets RPC (ext.Secrets).
type SecretProvider interface {
	Get(ctx context.Context, key string) (exists bool, value string, err error)
	PutIfAbsent(ctx context.Context, key, value string) error
}

// KeyRing encrypts/decrypts bot credentials with AES-256-GCM using a 32-byte key
// provisioned via Persona Hub's managed secrets store (never stored in state.json).
type KeyRing struct {
	aead cipher.AEAD
}

// NewKeyRing constructs an AES-256-GCM KeyRing from a 64-char hex key.
func NewKeyRing(hexKey string) (*KeyRing, error) {
	raw, err := hex.DecodeString(strings.TrimSpace(hexKey))
	if err != nil || len(raw) != 32 {
		return nil, errors.New("store: bot_secrets_key must be a 64-character hex string (32 bytes)")
	}
	block, err := aes.NewCipher(raw)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &KeyRing{aead: aead}, nil
}

// EnsureKeyRing fetches or generates-and-stores the 32-byte AES-GCM key in Persona Hub's managed secrets store.
func EnsureKeyRing(ctx context.Context, provider SecretProvider, fallbackHex string) (*KeyRing, error) {
	if strings.TrimSpace(fallbackHex) != "" {
		return NewKeyRing(fallbackHex)
	}
	if provider != nil {
		exists, val, err := provider.Get(ctx, SecretKeyName)
		if err == nil && exists && strings.TrimSpace(val) != "" {
			return NewKeyRing(val)
		}
		// Generate a fresh 32-byte key and store it with PutIfAbsent.
		var buf [32]byte
		if _, rerr := io.ReadFull(rand.Reader, buf[:]); rerr != nil {
			return nil, rerr
		}
		genHex := hex.EncodeToString(buf[:])
		if perr := provider.PutIfAbsent(ctx, SecretKeyName, genHex); perr == nil {
			return NewKeyRing(genHex)
		}
		// Another concurrent startup may have populated it; re-read once.
		if exists2, val2, err2 := provider.Get(ctx, SecretKeyName); err2 == nil && exists2 && strings.TrimSpace(val2) != "" {
			return NewKeyRing(val2)
		}
	}
	return nil, nil
}

// Seal encrypts plaintext into "sealed:v1:<base64(nonce||ciphertext)>".
func (k *KeyRing) Seal(plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	if strings.HasPrefix(plaintext, sealedPrefix) {
		return plaintext, nil
	}
	if k == nil || k.aead == nil {
		return "", errors.New("store: sealing key unavailable (grant permissions.secrets for bot_secrets_key)")
	}
	nonce := make([]byte, k.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	ct := k.aead.Seal(nonce, nonce, []byte(plaintext), nil)
	return sealedPrefix + base64.StdEncoding.EncodeToString(ct), nil
}

// Open decrypts a sealed string. Plaintext values without sealedPrefix are returned as-is for migration.
func (k *KeyRing) Open(value string) (string, error) {
	if value == "" || !strings.HasPrefix(value, sealedPrefix) {
		return value, nil
	}
	if k == nil || k.aead == nil {
		return "", errors.New("store: cannot decrypt sealed secret without bot_secrets_key")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(value, sealedPrefix))
	if err != nil {
		return "", fmt.Errorf("store: decode sealed secret: %w", err)
	}
	ns := k.aead.NonceSize()
	if len(raw) < ns {
		return "", errors.New("store: truncated sealed secret")
	}
	pt, err := k.aead.Open(nil, raw[:ns], raw[ns:], nil)
	if err != nil {
		return "", fmt.Errorf("store: open sealed secret: %w", err)
	}
	return string(pt), nil
}

// HasKeyRing reports whether a KeyRing is currently loaded.
func (s *Store) HasKeyRing() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.keyring != nil
}

// HasSealedSecrets reports whether any stored bot carries credentials that need unlocking.
func (s *Store) HasSealedSecrets() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, b := range s.data.Bots {
		if b.AppSecret != "" || b.Meeting.CalendarUserToken != "" {
			return true
		}
	}
	return false
}

// SetKeyRing attaches an AES-256-GCM KeyRing to s, decrypting any sealed credentials on disk
// and immediately re-sealing any legacy plaintext credentials.
func (s *Store) SetKeyRing(kr *KeyRing) error {
	if kr == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keyring = kr
	dirty := false
	for id, b := range s.data.Bots {
		if strings.HasPrefix(b.AppSecret, sealedPrefix) {
			if pt, err := kr.Open(b.AppSecret); err == nil {
				b.AppSecret = pt
			}
		} else if b.AppSecret != "" {
			dirty = true
		}
		if strings.HasPrefix(b.Meeting.CalendarUserToken, sealedPrefix) {
			if pt, err := kr.Open(b.Meeting.CalendarUserToken); err == nil {
				b.Meeting.CalendarUserToken = pt
			}
		} else if b.Meeting.CalendarUserToken != "" {
			dirty = true
		}
		s.data.Bots[id] = b
	}
	if dirty {
		return s.saveLocked()
	}
	return nil
}

// marshalSealedState returns JSON bytes where AppSecret and CalendarUserToken are sealed via KeyRing.
func (s *Store) marshalSealedStateLocked() ([]byte, error) {
	copyState := s.data
	copyState.Bots = make(map[string]BotConfig, len(s.data.Bots))
	for id, b := range s.data.Bots {
		if b.AppSecret != "" {
			if s.keyring == nil {
				return nil, errors.New("store: refusing to persist plaintext app_secret without bot_secrets_key")
			}
			sealed, err := s.keyring.Seal(b.AppSecret)
			if err != nil {
				return nil, err
			}
			b.AppSecret = sealed
		}
		if b.Meeting.CalendarUserToken != "" {
			if s.keyring == nil {
				return nil, errors.New("store: refusing to persist plaintext calendar_user_token without bot_secrets_key")
			}
			sealed, err := s.keyring.Seal(b.Meeting.CalendarUserToken)
			if err != nil {
				return nil, err
			}
			b.Meeting.CalendarUserToken = sealed
		}
		copyState.Bots[id] = b
	}
	return json.MarshalIndent(copyState, "", "  ")
}
