package main

import (
	"strings"
	"testing"
	"time"
)

var (
	benchSinkBool   bool
	benchSinkString string
	benchSinkIDs    []string
	benchSinkReport DocPrecheckReport
)

func BenchmarkStripInlineCodeSpansPathological(b *testing.B) {
	input := strings.Repeat("`a``b```c", 10000)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchSinkString = stripInlineCodeSpans(input)
	}
}

func BenchmarkStripMarkdownLinksPathological(b *testing.B) {
	cases := []struct {
		name  string
		input string
	}{
		{"unclosed_prefix", strings.Repeat("[a](", 24000)},
		{"balanced_links", strings.Repeat("[label](https://docs.example.org/Go_(programming_language)) ", 2000)},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				benchSinkString = stripMarkdownLinks(tc.input)
			}
		})
	}
}

func BenchmarkHasInventedURLUnclosedLinksPathological(b *testing.B) {
	input := strings.Repeat("[a](", 24000)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchSinkBool = hasInventedURL(input, "")
	}
}

func BenchmarkHasInventedURLUnclosedAngleLinksPathological(b *testing.B) {
	cases := []struct {
		name  string
		input string
	}{
		{"repeated_angle_open", strings.Repeat("[a](<", 24000)},
		{"repeated_angle_space", strings.Repeat("[a](<x ", 24000)},
		{"repeated_angle_nested_scheme", strings.Repeat("[a](<//x<", 24000)},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				benchSinkBool = hasInventedURL(tc.input, "")
			}
		})
	}
}

func BenchmarkParenTrackerLongWhitespacePathological(b *testing.B) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		doc  string
	}{
		{
			"leading_whitespace_repeated_ids",
			"## Background\n(" + strings.Repeat(" ", 120000) + "Billing " + strings.Repeat("1234567 ", 16000) + ") 73829104\n",
		},
		{
			"outside_whitespace_repeated_ids",
			"## Background\nBilling" + strings.Repeat(" ", 120000) + "(" + strings.Repeat("1234567 ", 16000) + ") 73829104\n",
		},
		{
			"tail_label_after_long_id_tag",
			"## Background\n(id:" + strings.Repeat(" ", 600) + "Billing 73829104)\n",
		},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				rep := PrecheckProposalDoc(tc.doc, nil, nil, now)
				benchSinkReport = rep
				benchSinkIDs = rep.FlaggedBareIDs()
			}
		})
	}
}
