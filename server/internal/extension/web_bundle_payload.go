package extension

import (
	"encoding/base64"
	"net/http"
	"slices"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extwire"
)

// Payload projects the sealed entry and local resources without opening package paths.
func (s *WebBundleSnapshot) Payload(use extwire.WebBundleInstance) extwire.WebBundlePayload {
	out := extwire.WebBundlePayload{
		Digest: use.Digest, Revision: use.PageRevision, Entry: s.Entry(), Assets: make(map[string]string),
	}
	for i, file := range s.contract.Files {
		data := s.data[i]
		switch {
		case file.Path == out.Entry:
			out.HTML = data
		case webKindByName(file.Path) == webJS:
			if out.Resources.Scripts == nil {
				out.Resources.Scripts = map[string]string{}
			}
			out.Resources.Scripts[file.Path] = data
		case webKindByName(file.Path) == webCSS:
			if out.Resources.Styles == nil {
				out.Resources.Styles = map[string]string{}
			}
			out.Resources.Styles[file.Path] = data
		default:
			kind := http.DetectContentType([]byte(data[:min(len(data), 512)]))
			switch kind {
			case "image/png", "image/jpeg", "image/webp":
				out.Assets[file.Path] = "data:" + kind + ";base64," + base64.StdEncoding.EncodeToString([]byte(data))
			}
		}
	}
	return out
}

func (s *WebBundleSnapshot) Action(name string) (wire.WebBundleActionMetadata, bool) {
	return s.contract.ActionMetadata[name], slices.Contains(s.contract.AllowedActions, name)
}

// WebBundleBackendMatches uses the package verifier's artifact check for an
// action, including development packages whose executable can change in place.
func (p *Extension) WebBundleBackendMatches(s *WebBundleSnapshot, platform string) bool {
	digest, err := webBundleBackendDigest(p.Full.Runtime, p.Dir, platform)
	return err == nil && digest == s.backend
}
