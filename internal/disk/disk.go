// Package disk tells what a mounted memory card is and formats it, through
// diskutil.
package disk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf16"
)

// Disk is what diskutil knows about a mounted volume.
type Disk struct {
	DeviceIdentifier string `json:"DeviceIdentifier"` // "disk4s1"
	ParentWholeDisk  string `json:"ParentWholeDisk"`
	MountPoint       string `json:"MountPoint"`
	VolumeName       string `json:"VolumeName"`
	FilesystemType   string `json:"FilesystemType"` // "exfat", "msdos", "apfs"…
	Size             int64  `json:"TotalSize"`
	Free             int64  `json:"FreeSpace"`
	OSInternalMedia  bool   `json:"OSInternalMedia"`
	SystemImage      bool   `json:"SystemImage"`
	RemovableMedia   bool   `json:"RemovableMedia"`
	Ejectable        bool   `json:"Ejectable"`
	WritableMedia    bool   `json:"WritableMedia"`
	WritableVolume   bool   `json:"WritableVolume"`
}

// diskutil runs diskutil with args and returns its standard output.
func diskutil(ctx context.Context, args ...string) ([]byte, error) {
	var out, errb bytes.Buffer
	cmd := exec.CommandContext(ctx, "/usr/sbin/diskutil", args...)
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = lastLine(out.String())
		}
		if msg == "" {
			return nil, err
		}
		return nil, errors.New(msg)
	}
	return out.Bytes(), nil
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// Info asks diskutil about the volume mounted at mount, or about a device
// such as "disk4s1".
func Info(ctx context.Context, mount string) (Disk, error) {
	out, err := diskutil(ctx, "info", "-plist", mount)
	if err != nil {
		return Disk{}, fmt.Errorf("无法读取存储卡信息：%w", err)
	}
	return parse(ctx, out)
}

// parse reads diskutil's plist, which plutil turns into JSON.
func parse(ctx context.Context, plist []byte) (Disk, error) {
	cmd := exec.CommandContext(ctx, "/usr/bin/plutil", "-convert", "json", "-o", "-", "-")
	cmd.Stdin = bytes.NewReader(plist)
	js, err := cmd.Output()
	if err != nil {
		return Disk{}, fmt.Errorf("无法读取存储卡信息：%w", err)
	}
	var d Disk
	if err := json.Unmarshal(js, &d); err != nil {
		return Disk{}, fmt.Errorf("无法读取存储卡信息：%w", err)
	}
	return d, nil
}

// Format is the diskutil name of the volume's file system when it is one a
// camera can use, or "".
func (d Disk) Format() string {
	switch d.FilesystemType {
	case "exfat":
		return "ExFAT"
	case "msdos":
		return "FAT32"
	}
	return ""
}

// Erasable tells why the volume mounted at mount must not be formatted, or
// returns nil. Only removable memory cards in a camera format qualify: never
// the Mac's own disk or a drive the user keeps files on.
func (d Disk) Erasable(mount string) error {
	switch {
	case d.DeviceIdentifier == "" || filepath.Clean(d.MountPoint) != filepath.Clean(mount):
		return errors.New("找不到存储卡，可能已拔出")
	case d.OSInternalMedia || d.SystemImage:
		return errors.New("这是电脑自带的磁盘，不能格式化")
	case !d.RemovableMedia || !d.Ejectable:
		return errors.New("这不是可移除的存储卡，为安全起见不在这里格式化")
	case d.Format() == "":
		return fmt.Errorf("这个卷的格式（%s）不是相机用的 exFAT 或 FAT32，为安全起见不在这里格式化", d.FilesystemType)
	case !d.WritableMedia:
		return errors.New("存储卡处于写保护状态，请把卡侧面的锁定开关推到解锁位置")
	}
	return nil
}

// Name is the volume name to give the card when it is formatted: its current
// one, if the file system allows it.
func (d Disk) Name() string {
	name := d.VolumeName
	if d.Format() == "FAT32" {
		// FAT labels are at most 11 plain upper-case characters.
		name = strings.ToUpper(name)
		if len(name) > 11 || strings.ContainsFunc(name, func(r rune) bool {
			return r < 0x20 || r > 0x7e || strings.ContainsRune(`"*+,./:;<=>?[\]|`, r)
		}) {
			return "UNTITLED"
		}
	} else if len(utf16.Encode([]rune(name))) > 15 || strings.ContainsFunc(name, func(r rune) bool {
		return r < 0x20 || strings.ContainsRune(`"*/:<>?\|`, r)
	}) {
		return "Untitled"
	}
	if strings.TrimSpace(name) == "" {
		return "Untitled"
	}
	return name
}

// Erase formats the volume of d, keeping the card's partition layout, file
// system and name, and returns where it is mounted afterwards ("" if it
// was not mounted again). It erases d's device only if that is still the
// volume at d.MountPoint.
func Erase(ctx context.Context, d Disk) (string, error) {
	now, err := Info(ctx, d.MountPoint)
	if err != nil {
		return "", err
	}
	if now.DeviceIdentifier != d.DeviceIdentifier {
		return "", errors.New("存储卡已更换，请重新打开格式化")
	}
	if err := now.Erasable(d.MountPoint); err != nil {
		return "", err
	}
	args := []string{"eraseVolume", now.Format(), now.Name(), now.DeviceIdentifier}
	_, err = diskutil(ctx, args...)
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "unmount") {
		// Spotlight or a thumbnail being read may hold the card for a moment.
		select {
		case <-time.After(2 * time.Second):
		case <-ctx.Done():
			return "", ctx.Err()
		}
		_, err = diskutil(ctx, args...)
	}
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unmount") {
			return "", errors.New("存储卡正被其他程序使用（例如 Finder 或照片），请关掉它们再试")
		}
		return "", fmt.Errorf("格式化失败：%w", err)
	}
	after, err := Info(ctx, now.DeviceIdentifier)
	if err != nil {
		return "", nil
	}
	return after.MountPoint, nil
}

// Eject unmounts the volume at mount and ejects its card.
func Eject(ctx context.Context, mount string) error {
	if _, err := diskutil(ctx, "eject", mount); err != nil {
		return fmt.Errorf("无法推出存储卡：%w", err)
	}
	return nil
}

// Trashed counts the items the current user moved to the trash from the
// volume at mount, which formatting removes for good.
func Trashed(mount string) int {
	entries, err := os.ReadDir(filepath.Join(mount, ".Trashes", fmt.Sprint(os.Getuid())))
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".") {
			n++
		}
	}
	return n
}
