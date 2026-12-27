package machinefile

import (
	"bytes"
	"errors"
	"io"
	"math"
)

// tailBlockSize is the backward-read block size for log tailing.
const tailBlockSize int64 = 32 << 10

// TailWindow reads the last bounded window of a size-byte file and trims it to the requested number
// of lines. It returns the selected bytes, the absolute offset of buf[0] in the file and whether the
// trim landed on an exact line boundary. The read is bounded by maxBytes and walks backwards in
// tailBlockSize chunks.
func TailWindow(r io.ReaderAt, size int64, lines, maxBytes int) (buf []byte, offset int64, trimmedByLines bool, err error) {
	if size <= 0 {
		return nil, 0, true, nil
	}
	if lines <= 0 {
		return nil, size, true, nil
	}
	if maxBytes <= 0 {
		return nil, size, false, nil
	}
	if r == nil {
		return nil, 0, false, errors.New("nil reader")
	}
	maxBytes64 := int64(maxBytes)
	readStart := max(int64(0), size-maxBytes64)
	pos := size
	var chunks [][]byte
	totalRead := int64(0)
	newlineCount := 0
	// If the file ends with '\n', that trailing newline terminates the last line, so we need
	// lines+1 newlines to find the start of the N-th line from the end.
	targetNewlines := lines

	for pos > readStart {
		step := min(tailBlockSize, pos-readStart)
		pos -= step
		chunk := make([]byte, step)
		nr, rerr := r.ReadAt(chunk, pos)
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return nil, 0, false, rerr
		}
		chunk = chunk[:nr]
		if len(chunk) == 0 {
			if totalRead > 0 {
				pos += step
				break
			}
			continue
		}
		if totalRead == 0 {
			if chunk[len(chunk)-1] == '\n' && lines < math.MaxInt {
				targetNewlines = lines + 1
			}
		} else if int64(len(chunk)) < step {
			// A short read before an already-collected suffix would leave an unread gap; stop cleanly.
			pos += step
			break
		}
		chunks = append(chunks, chunk)
		totalRead += int64(len(chunk))
		newlineCount += bytes.Count(chunk, []byte{'\n'})
		if newlineCount >= targetNewlines {
			break
		}
	}

	// Assemble collected chunks in forward order.
	buf = make([]byte, 0, totalRead)
	for i := len(chunks) - 1; i >= 0; i-- {
		buf = append(buf, chunks[i]...)
	}
	offset = pos

	// Trim to exact last N lines when we found enough newlines.
	if newlineCount >= targetNewlines {
		seen := 0
		for i := len(buf) - 1; i >= 0; i-- {
			if buf[i] == '\n' {
				seen++
				if seen == targetNewlines {
					offset += int64(i + 1)
					buf = buf[i+1:]
					trimmedByLines = true
					break
				}
			}
		}
	}

	// If we stopped mid-file due to maxBytes (not on an exact line boundary), advance to the next
	// full line.
	if offset > 0 && !trimmedByLines {
		if nl := bytes.IndexByte(buf, '\n'); nl >= 0 && nl+1 < len(buf) {
			offset += int64(nl + 1)
			buf = buf[nl+1:]
		} else {
			trimmed := TrimLeadingPartialRune(buf)
			offset += int64(len(buf) - len(trimmed))
			buf = trimmed
		}
	}
	return buf, offset, trimmedByLines, nil
}
