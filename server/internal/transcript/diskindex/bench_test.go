package diskindex

import (
	"bytes"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func BenchmarkRecordPutAtCapWith6000Files(b *testing.B) {
	const files = 6000
	const payloadSize = 2048
	// Put the cap just over 6000 small blobs so every PutBlob/PutRecord crosses maxBytes,
	// reproducing steady-state eviction on a full 128 MiB cache (~6000 files).
	capBytes := int64(files) * int64(payloadSize+blobHeader)
	s, err := Open(filepath.Join(b.TempDir(), "index"), capBytes)
	if err != nil {
		b.Fatal(err)
	}
	buf := make([]byte, payloadSize)
	for i := 0; i < files; i++ {
		copy(buf, fmt.Sprintf("seed-blob-%06d-", i))
		if _, err := s.PutBlob(buf); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		copy(buf, fmt.Sprintf("live-blob-%08d-", i))
		if _, err := s.PutBlob(buf); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRecordPutGet(b *testing.B) {
	s, err := Open(filepath.Join(b.TempDir(), "index"), 64<<20)
	if err != nil {
		b.Fatal(err)
	}
	payload := bytes.Repeat([]byte(`{"id":"tool#0","off":123456,"len":4096}`), 64)
	meta := NewMeta(1, 1<<20, time.Unix(1, 0), time.Unix(2, 0), 3, nil)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := s.PutRecord("items", "session", meta, payload); err != nil {
			b.Fatal(err)
		}
		if _, _, ok := s.GetRecord("items", "session"); !ok {
			b.Fatal("miss")
		}
	}
}

func BenchmarkBlobPutAndRead(b *testing.B) {
	s, err := Open(filepath.Join(b.TempDir(), "index"), 64<<20)
	if err != nil {
		b.Fatal(err)
	}
	data := bytes.Repeat([]byte("oversized tool output line\n"), 4096)
	ref, err := s.PutBlob(data)
	if err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		got, err := s.ReadBlob(ref)
		if err != nil || len(got) != len(data) {
			b.Fatal(err)
		}
	}
}
