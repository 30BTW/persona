package assistantwire

import "errors"

// ValidateDepth accepts an omitted classification on legacy records and an explicit clear on edits.
func ValidateDepth(depth string) error {
	switch depth {
	case "", DepthQuick, DepthDeep:
		return nil
	}
	return errors.New("depth must be quick or deep")
}

// DigestWindow uses local wall time. Start is inclusive and end is exclusive.
type DigestWindow struct {
	Start string `json:"start"`
	End   string `json:"end"`
	Depth string `json:"depth"`
}

type DigestWindows []DigestWindow

// CardDepths holds owner overrides by decision round, independent of the original approval payload.
type CardDepths map[string]string
