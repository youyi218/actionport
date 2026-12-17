package disk

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// card is what diskutil says about an SD card in the Mac's own reader.
var card = Disk{
	DeviceIdentifier: "disk4s1", ParentWholeDisk: "disk4", MountPoint: "/Volumes/SD_Card",
	VolumeName: "SD_Card", FilesystemType: "exfat", Size: 127977783296, Free: 74773168128,
	RemovableMedia: true, Ejectable: true, WritableMedia: true, WritableVolume: true,
}

func TestErasable(t *testing.T) {
	if err := card.Erasable("/Volumes/SD_Card/"); err != nil {
		t.Fatalf("a card in the reader: %v", err)
	}
	for name, tc := range map[string]struct {
		edit  func(*Disk)
		mount string
		want  string
	}{
		"another volume": {func(d *Disk) {}, "/Volumes/Other", "找不到"},
		"not mounted":    {func(d *Disk) { d.MountPoint = "" }, "/Volumes/SD_Card", "找不到"},
		"no device":      {func(d *Disk) { d.DeviceIdentifier = "" }, "/Volumes/SD_Card", "找不到"},
		"internal":       {func(d *Disk) { d.OSInternalMedia = true }, "/Volumes/SD_Card", "电脑自带"},
		"system image":   {func(d *Disk) { d.SystemImage = true }, "/Volumes/SD_Card", "电脑自带"},
		"fixed drive":    {func(d *Disk) { d.RemovableMedia = false }, "/Volumes/SD_Card", "可移除"},
		"not ejectable":  {func(d *Disk) { d.Ejectable = false }, "/Volumes/SD_Card", "可移除"},
		"apfs":           {func(d *Disk) { d.FilesystemType = "apfs" }, "/Volumes/SD_Card", "apfs"},
		"locked":         {func(d *Disk) { d.WritableMedia = false }, "/Volumes/SD_Card", "写保护"},
	} {
		d := card
		tc.edit(&d)
		err := d.Erasable(tc.mount)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want an error with %q", name, err, tc.want)
		}
	}
}

func TestName(t *testing.T) {
	for _, tc := range []struct{ fs, name, want string }{
		{"exfat", "SD_Card", "SD_Card"},
		{"exfat", "旅行 卡", "旅行 卡"},
		{"exfat", "ABCDEFGHIJKLMNOP", "Untitled"},
		{"exfat", "a:b", "Untitled"},
		{"exfat", " ", "Untitled"},
		{"msdos", "dji", "DJI"},
		{"msdos", "TOO LONG NAME", "UNTITLED"},
		{"msdos", "卡", "UNTITLED"},
	} {
		d := Disk{FilesystemType: tc.fs, VolumeName: tc.name}
		if got := d.Name(); got != tc.want {
			t.Errorf("%s %q: got %q, want %q", tc.fs, tc.name, got, tc.want)
		}
	}
}

func TestParse(t *testing.T) {
	plist := []byte(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>DeviceIdentifier</key><string>disk4s1</string>
<key>Ejectable</key><true/>
<key>FilesystemType</key><string>exfat</string>
<key>FreeSpace</key><integer>74773168128</integer>
<key>MountPoint</key><string>/Volumes/SD_Card</string>
<key>OSInternalMedia</key><false/>
<key>ParentWholeDisk</key><string>disk4</string>
<key>RemovableMedia</key><true/>
<key>SystemImage</key><false/>
<key>TotalSize</key><integer>127977783296</integer>
<key>VolumeName</key><string>SD_Card</string>
<key>WritableMedia</key><true/>
<key>WritableVolume</key><true/>
</dict></plist>`)
	d, err := parse(context.Background(), plist)
	if err != nil {
		t.Fatal(err)
	}
	if d != card {
		t.Fatalf("got %+v\nwant %+v", d, card)
	}
}

func TestTrashed(t *testing.T) {
	mount := t.TempDir()
	if Trashed(mount) != 0 {
		t.Fatal("no trash folder should count 0")
	}
	mine := filepath.Join(mount, ".Trashes", strconv.Itoa(os.Getuid()))
	if err := os.MkdirAll(mine, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"a.MP4", "a.LRF", ".DS_Store"} {
		if err := os.WriteFile(filepath.Join(mine, n), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := Trashed(mount); got != 2 {
		t.Fatalf("got %d, want 2", got)
	}
}

// TestEraseImage formats a disk image that looks like a card. It mounts a
// volume, so it only runs with DJI_DISK_TEST=1.
func TestEraseImage(t *testing.T) {
	if os.Getenv("DJI_DISK_TEST") != "1" {
		t.Skip("set DJI_DISK_TEST=1 to format a disk image")
	}
	ctx := context.Background()
	img := filepath.Join(t.TempDir(), "card.dmg")
	const name = "DJIDISKTEST"
	if out, err := exec.Command("hdiutil", "create", "-size", "64m", "-fs", "ExFAT", "-volname", name, "-layout", "MBRSPUD", img).CombinedOutput(); err != nil {
		t.Fatalf("hdiutil create: %v\n%s", err, out)
	}
	tmp, err := filepath.EvalSymlinks(t.TempDir()) // diskutil reports /private/var/…
	if err != nil {
		t.Fatal(err)
	}
	mount := filepath.Join(tmp, "mnt")
	if out, err := exec.Command("hdiutil", "attach", "-mountpoint", mount, img).CombinedOutput(); err != nil {
		t.Fatalf("hdiutil attach: %v\n%s", err, out)
	}
	t.Cleanup(func() {
		d, err := Info(ctx, mount)
		if err == nil && d.ParentWholeDisk != "" {
			_ = exec.Command("hdiutil", "detach", "-force", d.ParentWholeDisk).Run()
		}
	})
	if err := os.MkdirAll(filepath.Join(mount, "DCIM", "DJI_001"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mount, "DCIM", "DJI_001", "DJI_0001.MP4"), []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}

	d, err := Info(ctx, mount)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Erasable(mount); err != nil {
		t.Fatalf("a card image: %v", err)
	}
	stale := d
	stale.DeviceIdentifier = "disk999s1"
	if _, err := Erase(ctx, stale); err == nil || !strings.Contains(err.Error(), "更换") {
		t.Fatalf("erasing a device no longer at the mount point: %v", err)
	}
	if _, err := os.Stat(filepath.Join(mount, "DCIM")); err != nil {
		t.Fatal("refused erase must leave the card alone")
	}

	after, err := Erase(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	if after == "" {
		t.Fatal("not mounted again")
	}
	if _, err := os.Stat(filepath.Join(after, "DCIM")); !os.IsNotExist(err) {
		t.Fatalf("DCIM still there: %v", err)
	}
	e, err := Info(ctx, after)
	if err != nil {
		t.Fatal(err)
	}
	if e.VolumeName != name || e.FilesystemType != "exfat" || e.DeviceIdentifier != d.DeviceIdentifier {
		t.Fatalf("after erase: %+v", e)
	}
	if err := Eject(ctx, after); err != nil {
		t.Fatal(err)
	}
	if _, err := Info(ctx, d.DeviceIdentifier); err == nil {
		t.Fatal("still there after eject")
	}
}
