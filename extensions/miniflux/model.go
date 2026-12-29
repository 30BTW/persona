package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

type entry struct {
	ID          int64  `json:"id"`
	Title       string `json:"title"`
	URL         string `json:"url"`
	Author      string `json:"author"`
	Content     string `json:"content"`
	PublishedAt string `json:"published_at"`
	Status      string `json:"status"`
	Starred     bool   `json:"starred"`
	ReadingTime int    `json:"reading_time"`
	Feed        struct {
		ID       int64  `json:"id"`
		Title    string `json:"title"`
		SiteURL  string `json:"site_url"`
		Category struct {
			ID    int64  `json:"id"`
			Title string `json:"title"`
		} `json:"category"`
	} `json:"feed"`
}

type entryPage struct {
	Total   int     `json:"total"`
	Entries []entry `json:"entries"`
}

type feed struct {
	ID                int64  `json:"id"`
	Title             string `json:"title"`
	SiteURL           string `json:"site_url"`
	FeedURL           string `json:"feed_url"`
	ParsingErrorCount int    `json:"parsing_error_count"`
	CheckedAt         string `json:"checked_at"`
	Disabled          bool   `json:"disabled"`
	Category          struct {
		ID    int64  `json:"id"`
		Title string `json:"title"`
	} `json:"category"`
}

// feedList decodes GET /v1/feeds one element at a time and stops at maxFeeds
// before a hostile array can allocate unbounded memory.
type feedList []feed

func (l *feedList) UnmarshalJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '[' {
		return errors.New("expected feed array")
	}
	out := make([]feed, 0)
	for dec.More() {
		if len(out) >= maxFeeds {
			return errTooManyFeeds
		}
		var item feed
		if err := dec.Decode(&item); err != nil {
			return err
		}
		out = append(out, item)
	}
	end, err := dec.Token()
	if err != nil || end != json.Delim(']') {
		return errors.New("invalid feed array")
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("trailing JSON value")
	}
	*l = out
	return nil
}

type feedCounters struct {
	Reads   map[string]int `json:"reads"`
	Unreads map[string]int `json:"unreads"`
}

func decodeBoundedCounterMap(dec *json.Decoder, total *int) (map[string]int, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if tok == nil {
		return nil, nil
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return nil, errors.New("expected counter map")
	}
	out := make(map[string]int)
	for dec.More() {
		if *total >= maxCounterEntries {
			return nil, errTooManyCounters
		}
		keyTok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, errors.New("invalid counter map")
		}
		var value int
		if err := dec.Decode(&value); err != nil {
			return nil, err
		}
		out[key] = value
		*total++
	}
	end, err := dec.Token()
	if err != nil || end != json.Delim('}') {
		return nil, errors.New("invalid counter map")
	}
	return out, nil
}

// UnmarshalJSON decodes the reads and unreads maps while bounding their total
// entry count, tolerating missing or null maps.
func (c *feedCounters) UnmarshalJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return errors.New("expected counters object")
	}
	var out feedCounters
	total := 0
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return err
		}
		key, ok := keyTok.(string)
		if !ok {
			return errors.New("invalid counters object")
		}
		switch key {
		case "reads":
			m, err := decodeBoundedCounterMap(dec, &total)
			if err != nil {
				return err
			}
			out.Reads = m
		case "unreads":
			m, err := decodeBoundedCounterMap(dec, &total)
			if err != nil {
				return err
			}
			out.Unreads = m
		default:
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return err
			}
		}
	}
	end, err := dec.Token()
	if err != nil || end != json.Delim('}') {
		return errors.New("invalid counters object")
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("trailing JSON value")
	}
	*c = out
	return nil
}
