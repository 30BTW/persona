package kbwire

// Search stop outcomes describe whether a KB search covered its candidates. They are stable enum values for tool
// output, HTTP responses and slow-search logs; they never contain a query, path or document text.
const (
	// SearchStopComplete means the search reached the end of every candidate it could scan. Result caps may still
	// have limited the ranked output, which is reported separately by truncated_by_limit.
	SearchStopComplete = "complete"
	// SearchStopQueueFull means the bounded waiting queue was already full.
	SearchStopQueueFull = "queue_full"
	// SearchStopQueueTimeout means the call ended before it acquired a scan slot, so no file was searched.
	SearchStopQueueTimeout = "queue_timeout"
	// SearchStopScanTruncated means scanning stopped before completion and produced no hits.
	SearchStopScanTruncated = "scan_truncated"
	// SearchStopPartialResults means scanning stopped before completion but returned hits found before the stop.
	SearchStopPartialResults = "partial_results"
	// SearchStopResultLimit means the scan completed and the result/candidate cap truncated the returned hits.
	SearchStopResultLimit = "result_limit"
	// SearchStopCanceled means the caller's context was canceled.
	SearchStopCanceled = "canceled"
	// SearchStopIncomplete means the search did not prove completion for a reason this version does not classify.
	SearchStopIncomplete = "incomplete"
)

// Observed stop causes are more specific than the outcome and never speculate about host load.
const (
	SearchCauseNone        = "none"
	SearchCauseDeadline    = "deadline"
	SearchCauseCanceled    = "canceled"
	SearchCauseResultLimit = "result_limit"
	SearchCauseUnknown     = "unknown"
)

// SearchStopIsIncomplete reports whether a reason prevents the ordinary completed-empty wording. Result-limit
// truncation still has hits and is not an interrupted empty search.
func SearchStopIsIncomplete(reason string) bool {
	switch NormalizeSearchStop(reason) {
	case SearchStopQueueFull, SearchStopQueueTimeout, SearchStopScanTruncated, SearchStopPartialResults, SearchStopCanceled, SearchStopIncomplete:
		return true
	default:
		return false
	}
}

// NormalizeSearchStop folds an empty or unrecognized value to incomplete so adapters cannot echo arbitrary text or
// accidentally treat an unknown stop as complete.
func NormalizeSearchStop(reason string) string {
	switch reason {
	case SearchStopComplete, SearchStopQueueFull, SearchStopQueueTimeout, SearchStopScanTruncated, SearchStopPartialResults,
		SearchStopResultLimit, SearchStopCanceled, SearchStopIncomplete:
		return reason
	default:
		return SearchStopIncomplete
	}
}

// NormalizeSearchCause folds an unrecognized cause to unknown; it never derives a cause from an error string.
func NormalizeSearchCause(cause string) string {
	switch cause {
	case SearchCauseNone, SearchCauseDeadline, SearchCauseCanceled, SearchCauseResultLimit, SearchCauseUnknown:
		return cause
	default:
		return SearchCauseUnknown
	}
}
