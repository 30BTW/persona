package healthhost

import (
	"context"
	"io"
	"net/http"
)

// These values belong to Health's private plugin compatibility surface. extmgr only transports them and never
// interprets their meaning.
const (
	compatInternalPrefix = "/__health_compat/v1"
	compatMarkerHeader   = "X-Persona-Health-Compat"

	compatWaterStorageKeyHeader = "X-Health-Water-Storage-Key"
	compatWaterInstalledHeader  = "X-Health-Water-Installed"
	compatWaterEnabledHeader    = "X-Health-Water-Enabled"
)

func newCompatRequest(ctx context.Context, method, suffix string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, "http://module.invalid"+compatInternalPrefix+suffix, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set(compatMarkerHeader, "1")
	return req, nil
}

func dispatchCompat(transport CompatTransport, w http.ResponseWriter, r *http.Request, suffix string) error {
	r.Header.Set(compatMarkerHeader, "1")
	return transport.ServeInternalHTTP(w, r, ProviderID, compatInternalPrefix+suffix, r.Header)
}
