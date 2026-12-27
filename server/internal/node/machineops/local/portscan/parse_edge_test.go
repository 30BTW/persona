package portscan

import (
	"encoding/binary"
	"fmt"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestParseLsofEdgeCases(t *testing.T) {
	t.Run("CRLF line endings preserve pid, cmd, and port", func(t *testing.T) {
		in := "p4242\r\ncnode\r\nf23\r\nn[::1]:5173\r\np4300\r\ncPython\r\nn*:8000\r\n"
		got := parseLsof(in)
		want := []Listener{
			{pid: 4242, port: 5173, addr: "::1", cmd: "node"},
			{pid: 4300, port: 8000, addr: "*", cmd: "Python"},
		}
		if !slices.Equal(got, want) {
			t.Fatalf("parseLsof(CRLF) =\n got %+v\nwant %+v", got, want)
		}
	})

	t.Run("rejects missing/invalid pid, out-of-range port, and connected arrow sockets", func(t *testing.T) {
		in := strings.Join([]string{
			"n127.0.0.1:8080",                  // before any p<pid>
			"pbad",                             // malformed pid resets current pid
			"cbadproc",                         //
			"n127.0.0.1:8081",                  // pid <= 0 must be skipped
			"p0",                               // zero pid
			"n127.0.0.1:8082",                  //
			"p-5",                              // negative pid
			"n127.0.0.1:8083",                  //
			"p5000",                            // valid pid
			"cnode",                            //
			"n127.0.0.1:0",                     // port 0
			"n127.0.0.1:65536",                 // port > 65535
			"n*:99999",                         // port > 65535
			"n127.0.0.1:8080->127.0.0.1:54321", // connected IPv4 socket
			"n[::1]:3000->[::1]:55555",         // connected IPv6 socket
			"n127.0.0.1:3000",                  // valid listener
			"n[::1]:65535",                     // max valid TCP port
		}, "\n") + "\n"
		got := parseLsof(in)
		want := []Listener{
			{pid: 5000, port: 3000, addr: "127.0.0.1", cmd: "node"},
			{pid: 5000, port: 65535, addr: "::1", cmd: "node"},
		}
		if !slices.Equal(got, want) {
			t.Fatalf("parseLsof(edge) =\n got %+v\nwant %+v", got, want)
		}
	})
}

func TestParseProcNetListenRejectsZeroPort(t *testing.T) {
	tcp := strings.Join([]string{
		"  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode",
		"   0: 0100007F:0000 00000000:0000 0A 00000000:00000000 00:00000000 00:00000000  1000        0 101 1 0 100 0 0 10 0",
		"   1: 0100007F:1435 00000000:0000 0A 00000000:00000000 00:00000000 00:00000000  1000        0 102 1 0 100 0 0 10 0",
	}, "\n") + "\n"
	got := parseProcNet(tcp)
	if len(got) != 1 || got[102] != (Listener{port: 5173, addr: "127.0.0.1"}) {
		t.Fatalf("parseProcNet = %+v, want only inode 102 on port 5173 (port 0 skipped)", got)
	}
}

func TestParsePsRejectsNonPositivePIDAndNegativePPID(t *testing.T) {
	out := strings.Join([]string{
		"    0     0 ??       kernel_task",
		"   -1     0 ??       bogus",
		"  100    -2 ttys001  broken",
		"    1     0 ??       /sbin/launchd",
		"  200     1 ttys001  /opt/homebrew/bin/node",
	}, "\n") + "\n"
	procs := parsePs(out)
	if len(procs) != 2 {
		t.Fatalf("parsePs returned %d entries (%+v), want only pids 1 and 200", len(procs), procs)
	}
	if _, ok := procs[0]; ok {
		t.Fatal("pid 0 should be skipped")
	}
	if _, ok := procs[-1]; ok {
		t.Fatal("negative pid should be skipped")
	}
	if _, ok := procs[100]; ok {
		t.Fatal("negative ppid should be skipped")
	}
	if procs[200].cmd != "node" || procs[200].ppid != 1 {
		t.Fatalf("procs[200] = %+v", procs[200])
	}
}

func TestParseWinTCPCountOverflowBounded(t *testing.T) {
	row := winTCP4Row(winTCPListen, "127.0.0.1", 5173, 4242)
	buf := make([]byte, 4+len(row))
	binary.LittleEndian.PutUint32(buf[0:4], 0xFFFFFFFF)
	copy(buf[4:], row)

	got := parseWinTCP4(buf)
	want := []Listener{{pid: 4242, port: 5173, addr: "127.0.0.1"}}
	if !slices.Equal(got, want) {
		t.Fatalf("parseWinTCP4(0xFFFFFFFF count) = %+v, want %+v", got, want)
	}
	if gotZero := parseWinTCP(buf, 0, func([]byte) (uint32, Listener) { return winTCPListen, Listener{port: 1} }); gotZero != nil {
		t.Fatalf("parseWinTCP with size=0 = %+v, want nil", gotZero)
	}
}

func TestRapidPortscanParsersInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		crlf := rapid.Bool().Draw(rt, "crlf")
		sep := "\n"
		if crlf {
			sep = "\r\n"
		}
		var b strings.Builder
		var want []Listener
		curPID := 0
		curCmd := ""
		n := rapid.IntRange(1, 30).Draw(rt, "records")
		for range n {
			kind := rapid.SampledFrom([]string{"pid", "cmd", "listen", "connected", "badport"}).Draw(rt, "kind")
			switch kind {
			case "pid":
				pid := rapid.IntRange(-2, 5000).Draw(rt, "pid")
				curPID = pid
				curCmd = ""
				fmt.Fprintf(&b, "p%d%s", pid, sep)
			case "cmd":
				curCmd = rapid.SampledFrom([]string{"node", "python3", "next-server (v15)"}).Draw(rt, "cmd")
				fmt.Fprintf(&b, "c%s%s", curCmd, sep)
			case "listen":
				addr := rapid.SampledFrom([]string{"*", "127.0.0.1", "[::1]", "[::]"}).Draw(rt, "addr")
				port := rapid.IntRange(0, 70000).Draw(rt, "port")
				fmt.Fprintf(&b, "n%s:%d%s", addr, port, sep)
				if curPID > 0 && port >= 1 && port <= 65535 {
					want = append(want, Listener{pid: curPID, port: port, addr: strings.Trim(addr, "[]"), cmd: curCmd})
				}
			case "connected":
				port := rapid.IntRange(1, 65535).Draw(rt, "peerPort")
				fmt.Fprintf(&b, "n127.0.0.1:8080->127.0.0.1:%d%s", port, sep)
			case "badport":
				fmt.Fprintf(&b, "n127.0.0.1:abc%s", sep)
			}
		}
		got := parseLsof(b.String())
		if !slices.Equal(got, want) {
			rt.Fatalf("parseLsof mismatch:\n got %+v\nwant %+v\ninput:\n%q", got, want, b.String())
		}

		// ProcNet zero-port vs valid-port invariant.
		portHex := rapid.IntRange(0, 65535).Draw(rt, "procPort")
		st := rapid.SampledFrom([]string{"0A", "01", "06"}).Draw(rt, "state")
		proc := fmt.Sprintf("header\n   0: 0100007F:%04X 00000000:0000 %s 00000000:00000000 00:00000000 00:00000000 1000 0 777 1 0 100 0 0 10 0\n", portHex, st)
		m := parseProcNet(proc)
		wantFound := st == "0A" && portHex > 0
		if _, ok := m[777]; ok != wantFound {
			rt.Fatalf("parseProcNet(port=%d, st=%s) found=%v, want %v", portHex, st, ok, wantFound)
		}
	})
}
