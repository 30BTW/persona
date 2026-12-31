package proto

import (
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxPublicModelName bounds a model's or a model pool's name in an answer to clients, in characters.
const maxPublicModelName = 128

// PublicUsageSource is the token a usage source goes by in the answers clients read: the same one on a seat and on a
// launcher's quota route, so that a client can match them. The ID itself stays inside, because that of a source an
// extension contributes spells out the extension and the contribution ("extension:<extension>/<contribution>").
func PublicUsageSource(id string) string {
	if id == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("usage-source\x00" + id))
	return "source-" + hex.EncodeToString(sum[:8])
}

// PublicModelName is the name of a model or a model pool as an answer to clients may carry it. A host a gateway puts
// in front of a model is left out (SameLauncherModel matches the rest); "" when the name is an address, a path, an
// email or an internal ID, or is too long to be a name.
func PublicModelName(name string) string {
	name = strings.TrimSpace(name)
	lower := strings.ToLower(name)
	if strings.Contains(lower, "://") || strings.Contains(lower, "extension:") || strings.ContainsAny(name, `\~`) ||
		!utf8.ValidString(name) || strings.ContainsFunc(name, unicode.IsControl) {
		return ""
	}
	for {
		head, rest, routed := strings.Cut(name, "/")
		if !routed || !strings.ContainsAny(head, ".:") {
			break
		}
		name = rest
	}
	if isNetworkAddress(name) || strings.HasPrefix(name, "/") || utf8.RuneCountInString(name) > maxPublicModelName {
		return ""
	}
	if _, after, ok := strings.Cut(name, "@"); ok { // a dated model has an "@" too: claude-3-5-sonnet@20240620
		if domain, _, _ := strings.Cut(after, "/"); strings.Contains(domain, ".") {
			return ""
		}
	}
	return name
}

// isNetworkAddress reports whether name is an IP address, with any port or none, or a host with a port. A host's port has
// at least two digits here: a model's version ends in one ("claude-v2:1").
func isNetworkAddress(name string) bool {
	if _, err := netip.ParseAddr(strings.Trim(name, "[]")); err == nil {
		return true
	}
	if _, err := netip.ParseAddrPort(name); err == nil {
		return true
	}
	_, port, err := net.SplitHostPort(name)
	if err != nil {
		return false
	}
	n, err := strconv.ParseUint(port, 10, 16)
	return err == nil && n >= 10
}
