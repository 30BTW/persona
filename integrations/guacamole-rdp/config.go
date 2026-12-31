package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxConfigBytes = 1 << 20
	viewerSuffix   = "/api/rdp-viewer/"
	localGateway   = "host.persona.internal"
)

var machineID = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

type rdpTarget struct {
	Hostname        string `json:"hostname"`
	Port            int    `json:"port"`
	Username        string `json:"username"`
	Password        string `json:"password"`
	Domain          string `json:"domain,omitempty"`
	CertFingerprint string `json:"cert_fingerprint"`
}

type config struct {
	ViewerURL    *url.URL
	GuacamoleURL *url.URL
	Secret       [16]byte
	Targets      map[string]rdpTarget
}

func trimJSONSpace(b []byte) []byte {
	start := 0
	for start < len(b) && (b[start] == ' ' || b[start] == '\t' || b[start] == '\n' || b[start] == '\r') {
		start++
	}
	end := len(b)
	for end > start && (b[end-1] == ' ' || b[end-1] == '\t' || b[end-1] == '\n' || b[end-1] == '\r') {
		end--
	}
	return b[start:end]
}

func validPortString(raw string) bool {
	if raw == "" {
		return true
	}
	n, err := strconv.Atoi(raw)
	return err == nil && n >= 1 && n <= 65535 && strconv.Itoa(n) == raw
}

func loadConfig(location string) (config, error) {
	linfo, err := os.Lstat(location)
	if err != nil {
		return config{}, err
	}
	if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() || linfo.Mode().Perm()&0o077 != 0 {
		return config{}, errors.New("configuration must be a private regular file (chmod 600)")
	}
	if linfo.Size() > maxConfigBytes {
		return config{}, errors.New("invalid Guacamole RDP configuration JSON")
	}
	file, err := os.Open(location)
	if err != nil {
		return config{}, err
	}
	defer file.Close()
	finfo, err := file.Stat()
	if err != nil {
		return config{}, err
	}
	if !finfo.Mode().IsRegular() || finfo.Mode().Perm()&0o077 != 0 || !os.SameFile(linfo, finfo) {
		return config{}, errors.New("configuration must be a private regular file (chmod 600)")
	}
	return parseConfig(file)
}

func parseConfig(input io.Reader) (config, error) {
	data, err := io.ReadAll(io.LimitReader(input, maxConfigBytes+1))
	if err != nil || len(data) > maxConfigBytes {
		return config{}, errors.New("invalid Guacamole RDP configuration JSON")
	}
	trimmed := trimJSONSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return config{}, errors.New("invalid Guacamole RDP configuration JSON")
	}
	var raw struct {
		ViewerURL    string               `json:"viewer_url"`
		GuacamoleURL string               `json:"guacamole_url"`
		Secret       string               `json:"json_secret_key"`
		Targets      map[string]rdpTarget `json:"targets"`
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(&raw) != nil || d.Decode(new(any)) != io.EOF {
		return config{}, errors.New("invalid Guacamole RDP configuration JSON")
	}
	viewer, err := parseServiceURL(raw.ViewerURL)
	if err != nil || viewer.Scheme != "https" || !strings.HasSuffix(viewer.Path, viewerSuffix) {
		return config{}, errors.New("viewer_url must be the HTTPS Persona viewer URL ending in " + viewerSuffix)
	}
	guacamole, err := parseServiceURL(raw.GuacamoleURL)
	if err != nil || !allowedGatewayURL(guacamole) {
		return config{}, errors.New("guacamole_url must use HTTPS or address a service on the extension host")
	}
	key, err := hex.DecodeString(raw.Secret)
	if err != nil || len(key) != 16 {
		return config{}, errors.New("json_secret_key must be a 32-digit hexadecimal key")
	}
	for id, target := range raw.Targets {
		if !machineID.MatchString(id) {
			return config{}, errors.New("target keys must be Persona machine IDs")
		}
		if err := target.validate(); err != nil {
			return config{}, fmt.Errorf("target %s: %w", id, err)
		}
		raw.Targets[id] = target
	}
	return config{
		ViewerURL: viewer, GuacamoleURL: guacamole, Secret: [16]byte(key), Targets: raw.Targets,
	}, nil
}

func parseServiceURL(value string) (*url.URL, error) {
	if value == "" || !utf8.ValidString(value) || strings.ContainsAny(value, "?#") {
		return nil, errors.New("invalid service URL")
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return nil, errors.New("invalid service URL")
		}
	}
	u, err := url.Parse(value)
	if err != nil || u.Hostname() == "" || !validPortString(u.Port()) || u.User != nil ||
		u.ForceQuery || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" ||
		strings.ContainsRune(u.Path, '\\') ||
		(u.Path != "" && path.Clean(u.Path) != strings.TrimSuffix(u.Path, "/") && u.Path != "/") {
		return nil, errors.New("invalid service URL")
	}
	return u, nil
}

func allowedGatewayURL(u *url.URL) bool {
	if u.Scheme == "https" {
		return true
	}
	if u.Scheme != "http" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	ip, err := netip.ParseAddr(host)
	return host == localGateway || host == "localhost" || (err == nil && ip.IsLoopback())
}

func isASCIIHex(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func normalizeSHA256Fingerprint(raw string) (string, error) {
	var clean string
	switch len(raw) {
	case 64:
		for i := range len(raw) {
			if !isASCIIHex(raw[i]) {
				return "", errors.New("cert_fingerprint must contain a SHA-256 fingerprint")
			}
		}
		clean = raw
	case 95:
		var b strings.Builder
		b.Grow(64)
		for i := range len(raw) {
			if i%3 == 2 {
				if raw[i] != ':' {
					return "", errors.New("cert_fingerprint must contain a SHA-256 fingerprint")
				}
				continue
			}
			if !isASCIIHex(raw[i]) {
				return "", errors.New("cert_fingerprint must contain a SHA-256 fingerprint")
			}
			b.WriteByte(raw[i])
		}
		clean = b.String()
	default:
		return "", errors.New("cert_fingerprint must contain a SHA-256 fingerprint")
	}
	fingerprint, err := hex.DecodeString(clean)
	if err != nil || len(fingerprint) != 32 {
		return "", errors.New("cert_fingerprint must contain a SHA-256 fingerprint")
	}
	// FreeRDP matches the pin against its colon-separated certificate digest.
	return strings.ReplaceAll(fmt.Sprintf("% x", fingerprint), " ", ":"), nil
}

func (t *rdpTarget) validate() error {
	if t.Hostname == "" || !utf8.ValidString(t.Hostname) || strings.TrimSpace(t.Hostname) != t.Hostname ||
		strings.ContainsAny(t.Hostname, " /\\@?#") ||
		t.Port < 1 || t.Port > 65535 || t.Username == "" || t.Password == "" {
		return errors.New("hostname, port, username and password are required")
	}
	for _, r := range t.Hostname {
		if unicode.IsControl(r) {
			return errors.New("hostname, port, username and password are required")
		}
	}
	normalized, err := normalizeSHA256Fingerprint(t.CertFingerprint)
	if err != nil {
		return err
	}
	t.CertFingerprint = normalized
	return nil
}
