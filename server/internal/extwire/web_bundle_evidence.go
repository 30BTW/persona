package extwire

import (
	"encoding/base64"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"unicode/utf8"
)

func (r WebBundleReviewRun) Valid() bool {
	b, s := r.Job.Binding, r.Snapshot
	return b.Identity == s.Identity && b.Digest == s.Digest && b.ActivationID != "" && b.JobID != "" && b.RunID != "" &&
		IsWebBundleReviewSession(string(b.SessionID)) && s.Valid()
}

// WebBundleReviewData encodes the complete sealed snapshot as untrusted model
// input. Text files remain readable to the model; binary files retain every byte.
func WebBundleReviewData(s PageSnapshot) ([]byte, WebBundleReviewFailure) {
	if s.EvidenceTooLarge {
		return nil, ReviewTruncated
	}
	if !s.CompleteFiles() {
		return nil, ReviewMissing
	}
	type content struct {
		Encoding string `json:"encoding"`
		Data     string `json:"data"`
	}
	files := make(map[string]content, len(s.Contents))
	for p, b := range s.Contents {
		if utf8.Valid(b) {
			files[p] = content{Encoding: "utf-8", Data: string(b)}
		} else {
			files[p] = content{Encoding: "base64", Data: base64.StdEncoding.EncodeToString(b)}
		}
	}
	data, err := json.Marshal(struct {
		PageSnapshot
		Contents map[string]content `json:"contents"`
	}{s, files})
	if err != nil || len(data) > WebBundleReviewEvidenceLimit {
		return nil, ReviewTruncated
	}
	return data, ""
}

const WebBundleReviewSchema = `{"type":"object","properties":{"verdict":{"type":"string","enum":["PASS","HIGH_RISK","INCOMPLETE"]},"summary":{"type":"string"},"findings":{"type":"array","items":{"type":"string"}}},"required":["verdict","summary","findings"],"additionalProperties":false}`

// DecodeWebBundleReviewResult accepts exactly one verdict object from a model.
// The server supplies failure codes. RejectUnknownMembers is the json/v2
// equivalent of DisallowUnknownFields and also matches field names exactly.
func DecodeWebBundleReviewResult(raw []byte) WebBundleReviewResult {
	var report struct {
		Verdict  WebBundleVerdict `json:"verdict"`
		Summary  string           `json:"summary"`
		Findings []*string        `json:"findings"`
	}
	incomplete := IncompleteWebBundleReview(ReviewTruncated)
	if jsonv2.Unmarshal(raw, &report, jsonv2.RejectUnknownMembers(true)) != nil ||
		report.Findings == nil || len(report.Findings) > 64 {
		return incomplete
	}
	result := WebBundleReviewResult{Verdict: report.Verdict, Summary: report.Summary, Findings: make([]string, len(report.Findings))}
	for i, finding := range report.Findings {
		if finding == nil {
			return incomplete
		}
		result.Findings[i] = *finding
	}
	if !result.Valid() {
		return incomplete
	}
	return result
}
