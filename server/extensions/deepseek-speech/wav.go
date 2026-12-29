package deepseekspeech

import (
	"bytes"
	"encoding/binary"
	"math"
)

const (
	sampleRate        = 16000
	bytesPerSec       = sampleRate * 2 // mono PCM16LE at 16 kHz
	maxWAVHeaderBytes = 64 << 10       // cap scanned RIFF/WAVE header bytes
)

const (
	wavFormatPCM        = 1
	wavFormatExtensible = 0xFFFE
)

// ksDataFormatSubtypePCM is the KSDATAFORMAT_SUBTYPE_PCM GUID
// (00000001-0000-0010-8000-00aa00389b71) used by WAVE_FORMAT_EXTENSIBLE.
var ksDataFormatSubtypePCM = [16]byte{
	0x01, 0x00, 0x00, 0x00,
	0x00, 0x00,
	0x10, 0x00,
	0x80, 0x00,
	0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71,
}

func samplesToSec(n int64) float64 { return float64(n) / sampleRate }

func secToSamples(s float64) int64 { return int64(s * sampleRate) }

// maxRecordingSeconds bounds frame times so secToSamples leaves ample headroom
// before the int64 sample clock could overflow or wrap.
const (
	maxRecordingSamples = math.MaxInt64/sampleRate - 3600*sampleRate
	maxRecordingSeconds = float64(maxRecordingSamples)
)

func validRecordingTime(s float64) bool {
	return !math.IsNaN(s) && !math.IsInf(s, 0) && s >= -maxRecordingSeconds && s <= maxRecordingSeconds
}

// encodeWAV wraps mono 16 kHz PCM16LE bytes in a standard 44-byte RIFF/WAVE header.
func encodeWAV(pcm []byte) []byte {
	n := len(pcm) &^ 1
	out := make([]byte, 44+n)
	copy(out[0:4], "RIFF")
	binary.LittleEndian.PutUint32(out[4:8], uint32(36+n))
	copy(out[8:12], "WAVE")
	copy(out[12:16], "fmt ")
	binary.LittleEndian.PutUint32(out[16:20], 16) // PCM fmt chunk size
	binary.LittleEndian.PutUint16(out[20:22], 1)  // AudioFormat = PCM
	binary.LittleEndian.PutUint16(out[22:24], 1)  // NumChannels = mono
	binary.LittleEndian.PutUint32(out[24:28], sampleRate)
	binary.LittleEndian.PutUint32(out[28:32], bytesPerSec)
	binary.LittleEndian.PutUint16(out[32:34], 2)  // BlockAlign
	binary.LittleEndian.PutUint16(out[34:36], 16) // BitsPerSample
	copy(out[36:40], "data")
	binary.LittleEndian.PutUint32(out[40:44], uint32(n))
	copy(out[44:], pcm[:n])
	return out
}

// parseWAVHeader checks whether buf starts with a valid mono 16-bit PCM
// RIFF/WAVE header (with fmt preceding data and bounded chunk offsets) and
// returns the offset of the raw PCM payload inside the "data" chunk and the
// sample rate.
func parseWAVHeader(buf []byte) (dataOffset int, rate int, ok bool) {
	if len(buf) < 44 || string(buf[0:4]) != "RIFF" || string(buf[8:12]) != "WAVE" {
		return 0, 0, false
	}
	limit := min(len(buf), maxWAVHeaderBytes)
	sawFmt := false
	pos := 12
	for pos+8 <= limit {
		id := string(buf[pos : pos+4])
		size := uint64(binary.LittleEndian.Uint32(buf[pos+4 : pos+8]))
		pos += 8
		if id == "data" {
			if !sawFmt {
				return 0, 0, false
			}
			return pos, rate, true
		}
		if id == "fmt " {
			if size < 16 || pos+16 > limit {
				return 0, 0, false
			}
			audioFormat := binary.LittleEndian.Uint16(buf[pos : pos+2])
			channels := binary.LittleEndian.Uint16(buf[pos+2 : pos+4])
			wavRate := int(binary.LittleEndian.Uint32(buf[pos+4 : pos+8]))
			bitsPerSample := binary.LittleEndian.Uint16(buf[pos+14 : pos+16])
			if channels != 1 || bitsPerSample != 16 {
				return 0, 0, false
			}
			switch audioFormat {
			case wavFormatPCM:
			case wavFormatExtensible:
				if size < 40 || pos+40 > limit {
					return 0, 0, false
				}
				cbSize := binary.LittleEndian.Uint16(buf[pos+16 : pos+18])
				validBits := binary.LittleEndian.Uint16(buf[pos+18 : pos+20])
				if cbSize < 22 || (validBits != 0 && validBits != 16) || !bytes.Equal(buf[pos+24:pos+40], ksDataFormatSubtypePCM[:]) {
					return 0, 0, false
				}
			default:
				return 0, 0, false
			}
			rate = wavRate
			sawFmt = true
		}
		step := size + (size & 1) // RIFF chunks are word-aligned
		if step > uint64(limit-pos) {
			return 0, 0, false
		}
		pos += int(step)
	}
	return 0, 0, false
}
