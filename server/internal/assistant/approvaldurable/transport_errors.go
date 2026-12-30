package approvaldurable

import "github.com/nwverse/persona/server/internal/assistant/outboundvoice"

// TransportErrors classifies the fixed pre-transport error families owned by the root.
type TransportErrors struct {
	attempted   error
	upgrade     error
	audit       error
	refused     error
	unavailable error
}

// NewTransportErrors stores the five sentinels used to classify pre-transport failures.
func NewTransportErrors(attempted, upgrade, audit, refused, unavailable error) TransportErrors {
	return TransportErrors{
		attempted:   attempted,
		upgrade:     upgrade,
		audit:       audit,
		refused:     refused,
		unavailable: unavailable,
	}
}

// OutboundPreTransportError reports whether err belongs to a pre-transport failure family.
func (e TransportErrors) OutboundPreTransportError(err error) bool {
	return outboundvoice.IsOutboundPreTransportError(err, e.attempted, e.upgrade, e.audit, e.refused, e.unavailable)
}
