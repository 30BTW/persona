package node

import (
	"context"
	"io"
	"net"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// rfbServer listens on the loopback and runs serve for each connection; its address.
func rfbServer(t *testing.T, serve func(net.Conn)) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); serve(c) }()
		}
	}()
	return l.Addr().String()
}

// desktop.status reads the RFB handshake only (#18142): the greeting and the security types offered, never a type
// chosen, so no sign-in and no credential.
func TestReadRFBHandshake(t *testing.T) {
	ctx := context.Background()

	t.Run("3.8 offers its types", func(t *testing.T) {
		chose := make(chan []byte, 1)
		addr := rfbServer(t, func(c net.Conn) {
			_, _ = c.Write([]byte("RFB 003.008\n"))
			v := make([]byte, 12)
			if _, err := io.ReadFull(c, v); err != nil || string(v) != "RFB 003.008\n" {
				return
			}
			_, _ = c.Write([]byte{2, 19, 2}) // VeNCrypt, VNC Authentication, as TigerVNC
			rest, _ := io.ReadAll(c)         // what the client sent after the offer: nothing, it closed
			chose <- rest
		})
		d := readRFBHandshake(ctx, addr)
		if !d.VNC || d.Version != "RFB 003.008" || !slices.Equal(d.SecurityTypes, []int{19, 2}) {
			t.Fatalf("%+v", d)
		}
		if rest := <-chose; len(rest) != 0 {
			t.Fatalf("no security type is chosen, nothing is signed in to: %v", rest)
		}
	})

	t.Run("3.3 names its one type", func(t *testing.T) {
		addr := rfbServer(t, func(c net.Conn) {
			_, _ = c.Write([]byte("RFB 003.003\n"))
			v := make([]byte, 12)
			if _, err := io.ReadFull(c, v); err != nil || string(v) != "RFB 003.003\n" {
				return
			}
			_, _ = c.Write([]byte{0, 0, 0, 2})
		})
		if d := readRFBHandshake(ctx, addr); !d.VNC || d.Version != "RFB 003.003" || !slices.Equal(d.SecurityTypes, []int{2}) {
			t.Fatalf("%+v", d)
		}
	})

	t.Run("a refusal still greeted", func(t *testing.T) {
		addr := rfbServer(t, func(c net.Conn) {
			_, _ = c.Write([]byte("RFB 003.008\n"))
			_, _ = io.ReadFull(c, make([]byte, 12))
			_, _ = c.Write([]byte{0, 0, 0, 0, 4, 'b', 'u', 's', 'y'})
		})
		if d := readRFBHandshake(ctx, addr); !d.VNC || len(d.SecurityTypes) != 0 {
			t.Fatalf("%+v", d)
		}
	})

	t.Run("not RFB", func(t *testing.T) {
		addr := rfbServer(t, func(c net.Conn) { _, _ = c.Write([]byte("SSH-2.0-OpenSSH_9.9\r\n")) })
		if d := readRFBHandshake(ctx, addr); d.VNC || d.Version != "" {
			t.Fatalf("%+v", d)
		}
	})

	t.Run("silent", func(t *testing.T) {
		addr := rfbServer(t, func(c net.Conn) { _, _ = io.ReadAll(c) })
		if d := readRFBHandshake(ctx, addr); d.VNC {
			t.Fatalf("%+v", d)
		}
	})

	t.Run("nothing listening", func(t *testing.T) {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := l.Addr().String()
		_ = l.Close()
		if d := readRFBHandshake(ctx, addr); d.VNC {
			t.Fatalf("%+v", d)
		}
	})
}

// The VNC port is configurable (#18142): PERSONA_DESKTOP_VNC_PORT alone when it is set, else 5900 then 5901-5909; the
// port reported is the one that greeted.
func TestDesktopPorts(t *testing.T) {
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == desktopPortEnv {
				return v
			}
			return ""
		}
	}
	if got := desktopPorts(env("5907")); !slices.Equal(got, []int{5907}) {
		t.Fatalf("configured: %v", got)
	}
	if got := desktopPorts(env(" 15900 ")); !slices.Equal(got, []int{15900}) {
		t.Fatalf("configured, a non-default port: %v", got)
	}
	defaults := []int{5900, 5901, 5902, 5903, 5904, 5905, 5906, 5907, 5908, 5909}
	for _, bad := range []string{"", "0", "70000", "vnc"} {
		if got := desktopPorts(env(bad)); !slices.Equal(got, defaults) {
			t.Fatalf("%q: the defaults: %v", bad, got)
		}
	}
}

func TestProbeDesktopReportsThePortThatGreeted(t *testing.T) {
	ctx := context.Background()
	greet := rfbServer(t, func(c net.Conn) {
		_, _ = c.Write([]byte("RFB 003.008\n"))
		_, _ = io.ReadFull(c, make([]byte, 12))
		_, _ = c.Write([]byte{1, 2})
	})
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	none := l.Addr().String()
	_ = l.Close()
	addrs := map[int]string{5900: none, 5901: greet, 15900: greet}

	// TigerVNC's vncserver on display :1: nothing on 5900, the desktop on 5901.
	d := probeDesktop(ctx, []int{5900, 5901, 5902}, func(p int) string { return addrs[p] })
	if !d.VNC || d.Port != 5901 || !slices.Equal(d.SecurityTypes, []int{2}) {
		t.Fatalf("display :1: %+v", d)
	}
	// A configured non-default port.
	if d := probeDesktop(ctx, []int{15900}, func(p int) string { return addrs[p] }); !d.VNC || d.Port != 15900 {
		t.Fatalf("configured 15900: %+v", d)
	}
	// Nothing anywhere: no VNC, no port.
	if d := probeDesktop(ctx, []int{5900}, func(p int) string { return addrs[p] }); d.VNC || d.Port != 0 || d.Checked.IsZero() {
		t.Fatalf("none: %+v", d)
	}
}

// desktop.status carries the hardware video channel the screen-share module advertises (screen_video), whether or not
// a VNC server greets: it rides the same screen session as the VNC port.
func TestDesktopStatusCarriesTheVideoChannel(t *testing.T) {
	old := desktopVideoStatus
	desktopVideoStatus = func(context.Context) *proto.ScreenVideo {
		return &proto.ScreenVideo{Version: 1, Codecs: []string{"h264"}, Permission: "granted"}
	}
	t.Cleanup(func() { desktopVideoStatus = old })
	d := desktopStatus(context.Background())
	if d.ScreenVideo == nil || d.ScreenVideo.Version != 1 || d.ScreenVideo.Permission != "granted" {
		t.Fatalf("desktop.status: %+v", d.ScreenVideo)
	}

	desktopVideoStatus = func(context.Context) *proto.ScreenVideo { return nil }
	if d := desktopStatus(context.Background()); d.ScreenVideo != nil {
		t.Fatalf("a node without a helper reports none: %+v", d.ScreenVideo)
	}
}
