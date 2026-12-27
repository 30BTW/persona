package sysmon

import (
	"fmt"
	"runtime"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestStorageMountinfoFiltersPseudoAndBindMounts(t *testing.T) {
	raw := []byte(`25 31 0:23 / /sys rw,nosuid,nodev - sysfs sysfs rw
26 31 0:24 / /proc rw,nosuid,nodev - proc proc rw
27 31 0:5 / /dev rw,nosuid - devtmpfs udev rw
29 31 0:26 / /run rw,nosuid,nodev - tmpfs tmpfs rw
30 31 0:28 / /tmp rw,nosuid,nodev - tmpfs tmpfs rw,size=4194304k
31 1 253:2 / / rw,relatime - ext4 /dev/vda2 rw
32 31 253:16 / /data00 rw,relatime - ext4 /dev/vdb rw
33 31 253:16 /sub/logs /var/log/app rw,relatime - ext4 /dev/vdb rw
34 31 7:0 / /snap/core/123 ro,nodev - squashfs /dev/loop0 ro
35 31 0:50 / /var/lib/docker/overlay2/abc/merged rw - overlay overlay rw
36 31 253:1 / /boot/efi ro,relatime - vfat /dev/vda1 ro
`)
	got := storageMountinfo(raw)
	if len(got) != 4 {
		t.Fatalf("got %d mounts (%+v), want 4 (/, /boot/efi, /data00, /tmp)", len(got), got)
	}
	wantMounts := []string{"/", "/boot/efi", "/data00", "/tmp"}
	for i, want := range wantMounts {
		if got[i].Mount != want {
			t.Errorf("mount[%d] = %q, want %q", i, got[i].Mount, want)
		}
	}
	if !got[1].ReadOnly {
		t.Errorf("/boot/efi ReadOnly = false, want true")
	}
	if got[2].Device != "/dev/vdb" || got[2].FSType != "ext4" || got[2].ReadOnly {
		t.Errorf("/data00 = %+v", got[2])
	}
	if got[3].FSType != "tmpfs" {
		t.Errorf("/tmp fstype = %q, want tmpfs", got[3].FSType)
	}
}

func TestStorageMountinfoIncludesContainerOverlayRoot(t *testing.T) {
	raw := []byte(`10 1 0:42 / / rw,relatime - overlay overlay rw
11 10 0:43 / /proc rw - proc proc rw
12 10 0:44 / /dev/shm rw - tmpfs shm rw
13 10 0:45 / /tmp rw - tmpfs tmpfs rw
`)
	got := storageMountinfo(raw)
	if len(got) != 2 || got[0].Mount != "/" || got[0].FSType != "overlay" || got[1].Mount != "/tmp" {
		t.Fatalf("container overlay mounts = %+v", got)
	}
}

func TestStorageMountsFallback(t *testing.T) {
	raw := []byte(`proc /proc proc rw 0 0
/dev/nvme0n1p2 / ext4 rw,relatime 0 0
/dev/nvme0n1p2 /var/bind ext4 rw,relatime 0 0
/dev/nvme1n1 /data00 xfs rw,relatime 0 0
tmpfs /tmp tmpfs rw 0 0
tmpfs /run tmpfs rw 0 0
`)
	got := storageMountsFallback(raw)
	if len(got) != 3 {
		t.Fatalf("got %d mounts (%+v), want 3", len(got), got)
	}
	if got[0].Mount != "/" || got[1].Mount != "/data00" || got[2].Mount != "/tmp" {
		t.Fatalf("unexpected fallback mounts: %+v", got)
	}
}

func TestStorageMountinfoResolvesTopmostOvermount(t *testing.T) {
	// / is mounted ro from /dev/vda1 and then overmounted rw by overlay; /dev/vda1 is also actively mounted on /host.
	// /data00 is mounted ro from /dev/vdb and then overmounted rw by /dev/vdc (xfs).
	// /scratch is mounted from /dev/vdd and then shadowed by a non-temp tmpfs, while /dev/vdd remains active on /archive.
	// /tmp is mounted from /dev/vde and then overmounted by tmpfs.
	raw := []byte(`20 1 253:1 / / ro,relatime - ext4 /dev/vda1 ro
21 20 0:42 / / rw,relatime - overlay overlay rw
22 21 253:1 / /host rw,relatime - ext4 /dev/vda1 rw
23 21 253:16 / /data00 ro,relatime - ext4 /dev/vdb ro
24 23 253:32 / /data00 rw,relatime - xfs /dev/vdc rw
25 21 253:48 / /scratch rw,relatime - ext4 /dev/vdd rw
26 25 0:55 / /scratch rw,nosuid - tmpfs tmpfs rw
27 21 253:48 / /archive rw,relatime - ext4 /dev/vdd rw
28 21 253:64 / /tmp rw,relatime - ext4 /dev/vde rw
29 28 0:56 / /tmp rw,nosuid - tmpfs tmpfs rw
`)
	got := storageMountinfo(raw)
	want := []storageMountEntry{
		{Mount: "/", Device: "overlay", FSType: "overlay", ReadOnly: false},
		{Mount: "/archive", Device: "/dev/vdd", FSType: "ext4", ReadOnly: false},
		{Mount: "/data00", Device: "/dev/vdc", FSType: "xfs", ReadOnly: false},
		{Mount: "/host", Device: "/dev/vda1", FSType: "ext4", ReadOnly: false},
		{Mount: "/tmp", Device: "tmpfs", FSType: "tmpfs", ReadOnly: false},
	}
	if len(got) != len(want) {
		t.Fatalf("storageMountinfo overmounts = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("entry[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestStorageMountsFallbackResolvesTopmostOvermount(t *testing.T) {
	raw := []byte(`/dev/vda1 / ext4 ro,relatime 0 0
overlay / overlay rw,relatime 0 0
/dev/vda1 /host ext4 rw,relatime 0 0
/dev/vdb /data00 ext4 ro,relatime 0 0
/dev/vdc /data00 xfs rw,relatime 0 0
/dev/vdd /scratch ext4 rw,relatime 0 0
tmpfs /scratch tmpfs rw 0 0
/dev/vdd /archive ext4 rw,relatime 0 0
/dev/vde /tmp ext4 rw,relatime 0 0
tmpfs /tmp tmpfs rw 0 0
`)
	got := storageMountsFallback(raw)
	want := []storageMountEntry{
		{Mount: "/", Device: "overlay", FSType: "overlay", ReadOnly: false},
		{Mount: "/archive", Device: "/dev/vdd", FSType: "ext4", ReadOnly: false},
		{Mount: "/data00", Device: "/dev/vdc", FSType: "xfs", ReadOnly: false},
		{Mount: "/host", Device: "/dev/vda1", FSType: "ext4", ReadOnly: false},
		{Mount: "/tmp", Device: "tmpfs", FSType: "tmpfs", ReadOnly: false},
	}
	if len(got) != len(want) {
		t.Fatalf("storageMountsFallback overmounts = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("entry[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestRapidLinuxMountTablesReflectTopmostActiveMounts(t *testing.T) {
	type spec struct {
		dev, root, point, fstype, source, opts string
	}
	points := []string{"/", "/data00", "/host", "/scratch", "/tmp", "/var/tmp", "/mnt/my disk"}
	sources := []struct {
		dev, source, fstype string
	}{
		{"253:1", "/dev/vda1", "ext4"},
		{"253:2", "/dev/vdb", "xfs"},
		{"253:3", "/dev/vdc", "btrfs"},
		{"0:42", "overlay", "overlay"},
		{"0:43", "tmpfs", "tmpfs"},
		{"0:44", "proc", "proc"},
		{"7:0", "/dev/loop0", "squashfs"},
	}
	roots := []string{"/", "/sub/bind"}
	optChoices := []string{"rw,relatime", "ro,relatime"}

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 18).Draw(rt, "n")
		var mi, mf strings.Builder
		top := make(map[string]spec)
		for i := range n {
			p := rapid.SampledFrom(points).Draw(rt, fmt.Sprintf("p%d", i))
			src := rapid.SampledFrom(sources).Draw(rt, fmt.Sprintf("s%d", i))
			root := rapid.SampledFrom(roots).Draw(rt, fmt.Sprintf("r%d", i))
			opts := rapid.SampledFrom(optChoices).Draw(rt, fmt.Sprintf("o%d", i))
			sp := spec{dev: src.dev, root: root, point: p, fstype: src.fstype, source: src.source, opts: opts}
			top[p] = sp

			escPoint := strings.ReplaceAll(p, " ", `\040`)
			fmt.Fprintf(&mi, "%d 1 %s %s %s %s - %s %s %s\n", 10+i, sp.dev, sp.root, escPoint, sp.opts, sp.fstype, sp.source, sp.opts)
			fmt.Fprintf(&mf, "%s %s %s %s 0 0\n", sp.source, escPoint, sp.fstype, sp.opts)
		}

		// storageMountinfo invariants: unique mountpoints, exact topmost metadata, unique block devices,
		// and every active eligible mount's block device is represented.
		gotMI := storageMountinfo([]byte(mi.String()))
		seenMIMount := map[string]bool{}
		seenMIDev := map[string]bool{}
		for _, e := range gotMI {
			if seenMIMount[e.Mount] {
				rt.Fatalf("storageMountinfo duplicate mount %q in %+v", e.Mount, gotMI)
			}
			seenMIMount[e.Mount] = true
			sp := top[e.Mount]
			if !includeLinuxStorageMount(sp.point, sp.source, sp.fstype, sp.root) {
				rt.Fatalf("storageMountinfo emitted excluded topmost mount %q: %+v (top=%+v)", e.Mount, e, sp)
			}
			if e.Device != sp.source || e.FSType != sp.fstype || e.ReadOnly != hasReadOnlyOption(sp.opts) {
				rt.Fatalf("storageMountinfo shadowed entry for %q: got=%+v top=%+v", e.Mount, e, sp)
			}
			if isBlockStorageDevice(sp.source, sp.fstype) {
				if seenMIDev[sp.dev] {
					rt.Fatalf("storageMountinfo duplicate block device %q in %+v", sp.dev, gotMI)
				}
				seenMIDev[sp.dev] = true
			}
		}
		for p, sp := range top {
			if !includeLinuxStorageMount(sp.point, sp.source, sp.fstype, sp.root) {
				continue
			}
			if isBlockStorageDevice(sp.source, sp.fstype) {
				if !seenMIDev[sp.dev] {
					rt.Fatalf("storageMountinfo dropped active block device %q at %q", sp.dev, p)
				}
			} else if !seenMIMount[p] {
				rt.Fatalf("storageMountinfo dropped active non-block storage mount %q", p)
			}
		}

		// diskMountinfo invariants: unique mountpoints, topmost entry is an eligible block mount, unique block devices.
		gotDiskMI := diskMountinfo([]byte(mi.String()))
		seenDiskMIMount := map[string]bool{}
		seenDiskMIDev := map[string]bool{}
		for _, p := range gotDiskMI {
			if seenDiskMIMount[p] {
				rt.Fatalf("diskMountinfo duplicate mount %q in %v", p, gotDiskMI)
			}
			seenDiskMIMount[p] = true
			sp := top[p]
			if !diskDevice(sp.source, sp.fstype) || (sp.root != "/" && sp.point != "/" && sp.fstype != "btrfs") {
				rt.Fatalf("diskMountinfo emitted ineligible topmost mount %q (top=%+v)", p, sp)
			}
			if seenDiskMIDev[sp.dev] {
				rt.Fatalf("diskMountinfo duplicate block device %q in %v", sp.dev, gotDiskMI)
			}
			seenDiskMIDev[sp.dev] = true
		}
		for p, sp := range top {
			if diskDevice(sp.source, sp.fstype) && (sp.root == "/" || sp.point == "/" || sp.fstype == "btrfs") {
				if !seenDiskMIDev[sp.dev] {
					rt.Fatalf("diskMountinfo dropped active block device %q at %q", sp.dev, p)
				}
			}
		}

		// storageMountsFallback and diskMounts invariants over /proc/self/mounts.
		gotMF := storageMountsFallback([]byte(mf.String()))
		seenMFMount := map[string]bool{}
		seenMFSrc := map[string]bool{}
		for _, e := range gotMF {
			if seenMFMount[e.Mount] {
				rt.Fatalf("storageMountsFallback duplicate mount %q in %+v", e.Mount, gotMF)
			}
			seenMFMount[e.Mount] = true
			sp := top[e.Mount]
			if !includeLinuxStorageMount(sp.point, sp.source, sp.fstype, "/") {
				rt.Fatalf("storageMountsFallback emitted excluded topmost mount %q: %+v (top=%+v)", e.Mount, e, sp)
			}
			if e.Device != sp.source || e.FSType != sp.fstype || e.ReadOnly != hasReadOnlyOption(sp.opts) {
				rt.Fatalf("storageMountsFallback shadowed entry for %q: got=%+v top=%+v", e.Mount, e, sp)
			}
			if isBlockStorageDevice(sp.source, sp.fstype) {
				if seenMFSrc[sp.source] {
					rt.Fatalf("storageMountsFallback duplicate block source %q in %+v", sp.source, gotMF)
				}
				seenMFSrc[sp.source] = true
			}
		}
		for p, sp := range top {
			if !includeLinuxStorageMount(sp.point, sp.source, sp.fstype, "/") {
				continue
			}
			if isBlockStorageDevice(sp.source, sp.fstype) {
				if !seenMFSrc[sp.source] {
					rt.Fatalf("storageMountsFallback dropped active block source %q at %q", sp.source, p)
				}
			} else if !seenMFMount[p] {
				rt.Fatalf("storageMountsFallback dropped active non-block storage mount %q", p)
			}
		}

		gotDiskMF := diskMounts([]byte(mf.String()))
		seenDiskMFMount := map[string]bool{}
		seenDiskMFSrc := map[string]bool{}
		for _, p := range gotDiskMF {
			if seenDiskMFMount[p] {
				rt.Fatalf("diskMounts duplicate mount %q in %v", p, gotDiskMF)
			}
			seenDiskMFMount[p] = true
			sp := top[p]
			if !diskDevice(sp.source, sp.fstype) {
				rt.Fatalf("diskMounts emitted ineligible topmost mount %q (top=%+v)", p, sp)
			}
			if seenDiskMFSrc[sp.source] {
				rt.Fatalf("diskMounts duplicate block source %q in %v", sp.source, gotDiskMF)
			}
			seenDiskMFSrc[sp.source] = true
		}
		for p, sp := range top {
			if diskDevice(sp.source, sp.fstype) && !seenDiskMFSrc[sp.source] {
				rt.Fatalf("diskMounts dropped active block source %q at %q", sp.source, p)
			}
		}
	})
}

func TestDarwinIncludeMount(t *testing.T) {
	cases := []struct {
		mount, dev, fs       string
		readOnly, dontBrowse bool
		want                 bool
	}{
		{"/", "/dev/disk3s1s1", "apfs", true, false, true},
		{"/System/Volumes/Data", "/dev/disk3s5", "apfs", false, true, true},
		{"/System/Volumes/VM", "/dev/disk3s6", "apfs", false, true, false},
		{"/System/Volumes/Preboot", "/dev/disk3s2", "apfs", false, true, false},
		{"/Volumes/WorkSSD", "/dev/disk4s1", "apfs", false, false, true},
		{"/dev", "devfs", "devfs", false, true, false},
		{"/dev/fd", "fdesc", "apfs", false, false, false},
		{"/developer", "/dev/disk5s1", "apfs", false, false, true},
		{"/private/var/vm", "/dev/disk3s6", "apfs", false, false, false},
		{"/private/var/vm/swapfile", "/dev/disk3s6", "apfs", false, false, false},
		{"/private/var/vms", "/dev/disk5s2", "apfs", false, false, true},
		{"/System/Volumes/Data/home", "map auto_home", "autofs", false, true, false},
	}
	for _, tc := range cases {
		if got := darwinIncludeMount(tc.mount, tc.dev, tc.fs, tc.readOnly, tc.dontBrowse); got != tc.want {
			t.Errorf("darwinIncludeMount(%q, %q) = %v, want %v", tc.mount, tc.fs, got, tc.want)
		}
	}
}

func TestBuildMountStatCapacityAndInodes(t *testing.T) {
	st := buildMountStat(
		storageMountEntry{Mount: "/data00", Device: "/dev/vdb", FSType: "ext4"},
		1000, 200, 150, 4096,
		10000, 1000,
	)
	if st.UsedBytes != 800*4096 || st.AvailBytes != 150*4096 || st.TotalBytes != 950*4096 {
		t.Fatalf("bytes = %+v", st)
	}
	if st.UsedPercent != 84.2 {
		t.Errorf("UsedPercent = %v, want 84.2", st.UsedPercent)
	}
	if st.InodesTotal != 10000 || st.InodesUsed != 9000 || st.InodesFree != 1000 {
		t.Errorf("inodes = %+v", st)
	}
	if st.InodesPercent == nil || *st.InodesPercent != 90 {
		t.Errorf("InodesPercent = %v, want 90", st.InodesPercent)
	}

	// Filesystem reporting 0 inodes (e.g. FAT/exFAT) leaves InodesPercent nil.
	noInodes := buildMountStat(
		storageMountEntry{Mount: "/boot/efi", Device: "/dev/vda1", FSType: "vfat", ReadOnly: true},
		100, 50, 50, 4096,
		0, 0,
	)
	if noInodes.InodesPercent != nil || !noInodes.ReadOnly {
		t.Errorf("noInodes = %+v", noInodes)
	}
}

func TestStorageMountsLive(t *testing.T) {
	mounts, supported := StorageMounts()
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		if !supported {
			t.Fatalf("StorageMounts supported = false on %s", runtime.GOOS)
		}
		if len(mounts) == 0 {
			t.Fatalf("StorageMounts returned 0 mounts on %s", runtime.GOOS)
		}
		for _, m := range mounts {
			if m.Mount == "" || m.TotalBytes <= 0 {
				t.Errorf("invalid mount stat: %+v", m)
			}
		}
	}
}

func BenchmarkStorageMounts(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		mounts, ok := StorageMounts()
		if (runtime.GOOS == "linux" || runtime.GOOS == "darwin") && (!ok || len(mounts) == 0) {
			b.Fatal("expected mounts")
		}
	}
}
