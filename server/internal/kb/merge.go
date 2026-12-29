package kb

import (
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// Without IDs, count equal lines in the same batch as one message.
func (l Line) repeatedInDay(have map[string]bool, zone *time.Location) bool {
	key := dupKey(strings.TrimSuffix(l.Format(zone), "\n"))
	seen := have[key]
	have[key] = true
	return seen
}

// Insert late messages before the first later minute, leaving existing rows
// and continuations in order. The writer already checked message identities.
func mergeDayLines(text string, lines []Line, zone *time.Location) string {
	var rows []string
	if text != "" {
		rows = strings.Split(text, "\n")
	}
	endsNL := strings.HasSuffix(text, "\n")
	if endsNL {
		rows = rows[:len(rows)-1] // the empty string after the last "\n"
	}
	// The minute of every message line that has one ("" for the others): where new lines may go.
	clock := make([]string, len(rows))
	for i, r := range rows {
		clock[i] = clockOf(r)
	}

	type insert struct {
		at   int    // the index of the row it goes in front of (len(rows): the end)
		hhmm string // its minute
		text string // as Line.Format writes it, without the last "\n"
	}
	var ins []insert
	for _, l := range lines {
		f := strings.TrimSuffix(l.Format(zone), "\n")
		hhmm := l.At.In(zone).Format("15:04")
		at := len(rows)
		for i, c := range clock {
			if c != "" && c > hhmm {
				at = i
				break
			}
		}
		ins = append(ins, insert{at: at, hhmm: hhmm, text: f})
	}
	if len(ins) == 0 {
		return text
	}
	sort.SliceStable(ins, func(i, j int) bool {
		if ins[i].at != ins[j].at {
			return ins[i].at < ins[j].at
		}
		return ins[i].hhmm < ins[j].hhmm
	})
	var b strings.Builder
	k := 0
	for i, r := range rows {
		for ; k < len(ins) && ins[k].at == i; k++ {
			b.WriteString(ins[k].text)
			b.WriteByte('\n')
		}
		b.WriteString(r)
		if i < len(rows)-1 || endsNL || k < len(ins) {
			b.WriteByte('\n')
		}
	}
	for ; k < len(ins); k++ {
		b.WriteString(ins[k].text)
		b.WriteByte('\n')
	}
	return b.String()
}

// dayKeys is what a day file's rows hold already: the dupKey of every message with its continuation lines, as
// Line.Format would write it. Each message is joined once, so a pasted log of many lines costs its size rather than
// its size times its lines.
func dayKeys(rows []string) map[string]bool {
	have := map[string]bool{}
	for i := 0; i < len(rows); i++ {
		if !strings.HasPrefix(rows[i], "- ") {
			continue
		}
		j := i
		for j+1 < len(rows) && strings.HasPrefix(rows[j+1], "  ") {
			j++
		}
		have[dupKey(strings.Join(rows[i:j+1], "\n"))] = true
		i = j // a continuation line starts no message
	}
	return have
}

// clockOf is the minute ("15:04") of a message line as Line.Format writes it, "" for any other line.
func clockOf(row string) string {
	if !strings.HasPrefix(row, "- ") || len(row) < 8 || row[7] != ' ' {
		return ""
	}
	hhmm := row[2:7]
	if _, err := time.Parse("15:04", hhmm); err != nil {
		return ""
	}
	return hhmm
}

// trailingMedia is one attachment at the end of a message as the archive writes it: "[附件]" with or without the link
// to the saved file, or a placeholder naming the kind of one imported history did not download.
var trailingMedia = lazyre.New(`\s*\[(?:附件|文件|视频|语音)\](?:\([^()\s]*\))?\s*$`) // i18n-ignore: archive data

// dupKey is what two messages (as Line.Format writes them, without the last "\n") are compared by: the text with its
// trailing attachments, however many and however written, folded into one mark. The live archive writes a file as
// "[附件](attachments/…)", or one "[附件]" for all of an old message's attachments; history writes "[文件]" per file
// and "[附件]" for an image it did not save. The same message must match either way, or every attachment at the
// boundary with the live archive would be written twice.
func dupKey(msg string) string {
	media := false
	for {
		loc := trailingMedia.FindStringIndex(msg)
		if loc == nil {
			break
		}
		msg, media = msg[:loc[0]], true
	}
	msg = strings.TrimRight(msg, " ")
	if media {
		msg += " \x00media"
	}
	return msg
}
