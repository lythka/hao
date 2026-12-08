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
