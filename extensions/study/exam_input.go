package main

import "encoding/json"

type examRequest struct {
	ExamDate string
	Topics   []string
	Rehearse int
	forecastOptions
}

// Keep the same session validation as study_forecast. Reject aliases and
// duplicates before re-encoding the shared subset. Only the exam date
// controls the number of days, so a second horizon is never accepted.
func examFields(raw json.RawMessage) (map[string]json.RawMessage, error) {
	return studyFields(raw, 6<<10, errExamInput)
}

func parseExam(raw json.RawMessage) (examRequest, error) {
	v, err := examFields(raw)
	if err != nil {
		return examRequest{}, err
	}
	var req examRequest
	if json.Unmarshal(v["exam_date"], &req.ExamDate) != nil || json.Unmarshal(v["topics"], &req.Topics) != nil ||
		len(req.Topics) < 1 || len(req.Topics) > maxExamTopics || v["days"] != nil || v["compare_limits"] != nil {
		return examRequest{}, errExamInput
	}
	if count, ok := v["rehearse"]; ok {
		if json.Unmarshal(count, &req.Rehearse) != nil || req.Rehearse < 1 || req.Rehearse > maxRehearsal {
			return examRequest{}, errExamInput
		}
	}
	delete(v, "topics")
	delete(v, "exam_date")
	delete(v, "rehearse")
	// The exact civil interval is checked against the snapshot's clock.
	v["days"], _ = json.Marshal(forecastDays)
	shared, err := json.Marshal(v)
	if err != nil {
		return examRequest{}, errExamInput
	}
	req.forecastOptions, err = parseForecast(shared)
	return req, err
}
