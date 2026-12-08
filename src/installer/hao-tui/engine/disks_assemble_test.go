package engine

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestIdentityRefusalIsTheEndOfRecheck(t *testing.T) {
	ctx := context.Background()
	h := FakeMac()
	id, err := IdentityOf(ctx, h, "disk4")
	if err != nil {
		t.Fatal(err)
	}
	if why := IdentityRefusal(ctx, h, "disk4", id); why != "" {
		t.Fatalf("the same drive: %q", why)
	}
	other := id
	other.Partitions = []string{"another"}
	want := Recheck(ctx, h, "disk4", other, External, 60*GB)
	if got := IdentityRefusal(ctx, h, "disk4", other); got != want || !strings.Contains(got, "partitions changed") {
		t.Fatalf("got %q, Recheck says %q", got, want)
	}
	if got := IdentityRefusal(ctx, h, "disk9", id); got != "the disk could not be read; reconnect it and try again" {
		t.Fatalf("a disk that is not there: %q", got)
	}
}

func TestContainersAsksOnlyForTheList(t *testing.T) {
	h := FakeMac()
	got, err := Containers(context.Background(), h, "/dev/disk0")
	if err != nil || !slices.Equal(got, []string{"disk1"}) {
		t.Fatalf("containers of disk0: %v %v", got, err)
	}
	if len(h.Ran) != 1 || strings.Join(h.Ran[0], " ") != "diskutil apfs list -plist" {
		t.Fatalf("commands: %v", h.Ran)
	}
	if !OnDisk("/dev/disk70s1", "disk70") || OnDisk("/dev/disk700s1", "disk70") || !OnDisk("disk70", "disk70") {
		t.Fatal("disk70 and disk700 are confused")
	}
}

func TestImageDevicesAreThoseOfTheFileItself(t *testing.T) {
	dir := t.TempDir()
	image := filepath.Join(dir, "a.img")
	if err := os.WriteFile(image, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(image, filepath.Join(dir, "link.img")); err != nil {
		t.Fatal(err)
	}
	entities := func(devs ...string) []any {
		var out []any
		for _, d := range devs {
			out = append(out, map[string]any{"dev-entry": d})
		}
		return out
	}
	info := Dict{"images": []any{
		map[string]any{"image-path": filepath.Join(dir, "other.img"), "system-entities": entities("/dev/disk8")},
		map[string]any{"image-path": filepath.Join(dir, "link.img"), "system-entities": entities("/dev/disk9", "/dev/disk9s1", "/dev/../etc")},
	}}
	if got := ImageDevices(info, image); !slices.Equal(got, []string{"disk9", "disk9s1"}) {
		t.Fatalf("devices: %v", got)
	}
	if got := ImageDevices(info, filepath.Join(dir, "none.img")); len(got) != 0 {
		t.Fatalf("an image that is not attached: %v", got)
	}
}
