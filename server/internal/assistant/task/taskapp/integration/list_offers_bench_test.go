package integration_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	w "github.com/nwverse/persona/server/internal/assistantwire"
)

// BenchmarkListWithOffers: a list of 200 tasks of which some wait for the owner's decision with an offer to execute.
// checked is a list answered as it was; rebuilt is one that another program's write made the manager build anew, after
// it had checked it. offers is how often a list worked an offer out.
func BenchmarkListWithOffers(b *testing.B) {
	for _, list := range offeringLists {
		for _, decisions := range []int{1, 2, 10} {
			tasks := newOfferingTasks(b, 200, decisions)
			read := func() {
				req := httptest.NewRequestWithContext(b.Context(), http.MethodGet, list, nil)
				req.Header.Set(w.RoleHeader, "full")
				res := httptest.NewRecorder()
				if tasks.svc.ServeHTTP(res, req); res.Code != http.StatusOK {
					b.Fatalf("%d %.300s", res.Code, res.Body)
				}
			}
			for name, before := range map[string]func(){"checked": func() {}, "rebuilt": tasks.touch} {
				b.Run(fmt.Sprintf("%s/decisions=%d/%s", strings.Trim(strings.SplitN(list, "?", 2)[0], "/api/v1"), decisions, name), func(b *testing.B) {
					read()
					var offers int32
					b.ReportAllocs()
					b.ResetTimer()
					for range b.N {
						b.StopTimer()
						before()
						tasks.store.resetCustody()
						b.StartTimer()
						read()
						offers = int32(tasks.store.custodyCount())
					}
					b.ReportMetric(float64(offers), "offers")
				})
			}
		}
	}
}
