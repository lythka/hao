package engine

import (
	"context"
	"strings"
	"testing"
)

func TestRefusalMatchesThePythonRules(t *testing.T) {
	ctx := context.Background()
	h := FakeMac()
	for disk, want := range map[string]string{
		"disk0":      "internal: this command writes only to an external disk",
		"disk1":      "virtual (disk image / RAM disk)",
		"disk3":      "virtual (disk image / RAM disk)",
		"disk4":      "",
		"/dev/disk4": "",
		"disk6":      "too small: 16.0 GB available; 60.0 GB required",
		"disk4s1":    "not a whole disk name (diskN)",
		"disk9":      "the disk could not be read; reconnect it and try again",
	} {
		if got := Refusal(ctx, h, disk, External, 60*GB); got != want {
			t.Errorf("%s: got %q, want %q", disk, got, want)
		}
	}
	if got := Refusal(ctx, h, "disk0", Internal, 60*GB); got != "holds the running system" {
		t.Errorf("disk0 internal: %q (the system's container disk1 has its store on disk0)", got)
	}
}

func TestDrivesListEveryExternalDiskWithItsReason(t *testing.T) {
	ds, err := Drives(context.Background(), FakeMac("disk4", "disk6"), External, 60*GB)
	if err != nil {
		t.Fatal(err)
	}
	if len(ds) != 2 || ds[0].Label() != "disk4  SanDisk Ultra 62.0 GB" || ds[0].Refusal != "" || ds[1].Refusal == "" {
		t.Fatalf("drives: %+v", ds)
	}
}

func TestRecheckNoticesASwappedDrive(t *testing.T) {
	ctx := context.Background()
	h := FakeMac()
	id, err := IdentityOf(ctx, h, "disk4")
	if err != nil {
		t.Fatal(err)
	}
	if why := Recheck(ctx, h, "disk4", id, External, 60*GB); why != "" {
		t.Fatalf("same drive refused: %s", why)
	}
	id.Media = "Another Stick"
	if why := Recheck(ctx, h, "disk4", id, External, 60*GB); !strings.Contains(why, "media changed") {
		t.Fatalf("swap not noticed: %q", why)
	}
}

// changed is FakeMac with another answer for one command; nil: the command fails.
func changed(command string, answer any) *Fake {
	f := FakeMac()
	was := f.Answer
	f.Answer = func(argv []string) ([]byte, bool) {
		if strings.Join(argv, " ") != command {
			return was(argv)
		}
		if s, ok := answer.(string); ok {
			return []byte(s), true
		}
		return EncodePlist(answer), answer != nil
	}
	return f
}

func TestAQuestionMacOSDoesNotAnswerRefusesTheDrive(t *testing.T) {
	ctx := context.Background()
	id, err := IdentityOf(ctx, FakeMac(), "disk4")
	if err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"diskutil info -plist disk4", "diskutil apfs list -plist", "diskutil info -plist /",
		"diskutil list -plist disk4", "df -P /kit"} {
		for _, answer := range []any{nil, "no plist"} {
			if command == "df -P /kit" && answer != nil {
				continue
			}
			if why := Recheck(ctx, changed(command, answer), "disk4", id, External, 60*GB, "/kit"); why == "" {
				t.Errorf("%s answered %v: the drive may be erased", command, answer)
			}
		}
	}
	for command, answer := range map[string]any{"diskutil apfs list -plist": map[string]any{}, "diskutil info -plist /": map[string]any{}} {
		if why := Recheck(ctx, changed(command, answer), "disk4", id, External, 60*GB); why == "" {
			t.Errorf("%s answered nothing: the drive may be erased", command)
		}
	}
}

func TestTheRunningSystemAndHaosOwnFilesOnTheDrive(t *testing.T) {
	ctx := context.Background()
	// the same when this Mac runs from an external drive
	h := changed("diskutil info -plist /", map[string]any{"DeviceIdentifier": "disk4s1"})
	if why := Refusal(ctx, h, "disk4", External, 60*GB); why != "holds the running system" {
		t.Error(why)
	}
	h = changed("diskutil apfs list -plist", map[string]any{"Containers": []any{map[string]any{"ContainerReference": "disk1",
		"PhysicalStores": []any{map[string]any{"DeviceIdentifier": "disk4s2"}}}}})
	if why := Refusal(ctx, h, "disk4", External, 60*GB); why != "holds the running system" {
		t.Error(why)
	}
	for device, want := range map[string]string{"/dev/disk4s2": "this is the drive the installer is running from", "/dev/disk44s2": ""} {
		h = changed("df -P /kit", "Filesystem 512-blocks Used Available Capacity Mounted on\n"+device+" 1 1 1 1% /Volumes/A B\n")
		if why := Refusal(ctx, h, "disk4", External, 60*GB, "/kit"); why != want {
			t.Errorf("%s: %q", device, why)
		}
	}
}

func TestADriveWithOneVolumeAndNoPartitionsIsKnownByItsVolume(t *testing.T) {
	ctx := context.Background()
	stick := func(uuid string) *Fake {
		return changed("diskutil info -plist disk4", map[string]any{"DeviceIdentifier": "disk4", "WholeDisk": true, "TotalSize": int64(62 * GB),
			"DeviceTreePath": "IODeviceTree:/disk4", "BusProtocol": "USB", "MediaName": "SanDisk Ultra", "Removable": true, "VolumeUUID": uuid})
	}
	id, err := IdentityOf(ctx, stick("ONE"), "disk4")
	if err != nil {
		t.Fatal(err)
	}
	if why := Recheck(ctx, stick("ONE"), "disk4", id, External, 0); why != "" {
		t.Error(why)
	}
	if why := Recheck(ctx, stick("TWO"), "disk4", id, External, 0); !strings.Contains(why, "partitions changed") {
		t.Errorf("another drive of the same model in the same port: %q", why)
	}
}

func TestPlistRoundTrip(t *testing.T) {
	v, err := DecodePlist(EncodePlist(map[string]any{"a": []any{int64(1), "x", true, 2.5}, "b": []byte("hi")}))
	if err != nil {
		t.Fatal(err)
	}
	d := AsDict(v)
	if a := d.List("a"); len(a) != 4 || a[0] != int64(1) || a[2] != true || string(d["b"].([]byte)) != "hi" {
		t.Fatalf("%#v", v)
	}
}

func TestOwnDisksAreMarkedEvenWhenDiskutilListsThem(t *testing.T) {
	ds, err := Drives(context.Background(), FakeMac(), External, 60*GB)
	if err != nil {
		t.Fatal(err)
	}
	own := map[string]bool{}
	for _, d := range ds {
		own[d.ID] = d.Own
	}
	if !own["disk0"] || !own["disk1"] || own["disk3"] || own["disk4"] || own["disk6"] {
		t.Fatalf("own: %v", own)
	}
}
