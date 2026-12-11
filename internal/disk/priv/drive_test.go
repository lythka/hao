package root

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lythka/hao/internal/core/diskio"
	coreplist "github.com/lythka/hao/internal/core/plist"
	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/disk/probe"
)

const home, kit = "/person", "/person/hao"

// mac is a Mac that exists only here: engine.FakeMac with a 62 GB stick as disk4, which can be erased, pulled out and
// swapped between any two commands.
type mac struct {
	t       *testing.T
	ran     []string
	before  func(command string) // a chance to pull the drive out
	changes map[string]coreplist.Dict
	on      map[string]string // folder -> device, for df
	fails   map[string]error
	erased  bool
	parts   []coreplist.Dict // after the erase
	mounts  map[string]string
	gone    bool // the disk that was opened does not answer any more
	open    bool
	chowned []string
}

func newMac(t *testing.T) *mac {
	part := func(n int, content, name string) coreplist.Dict {
		return coreplist.Dict{"DeviceIdentifier": fmt.Sprintf("disk4s%d", n), "Content": content, "VolumeName": name, "DiskUUID": fmt.Sprintf("NEW-%d", n)}
	}
	return &mac{t: t, changes: map[string]coreplist.Dict{}, fails: map[string]error{}, on: map[string]string{home: "/dev/disk1s1", kit: "/dev/disk1s1"},
		parts:  []coreplist.Dict{part(1, "EFI", "EFI"), part(2, "Microsoft Basic Data", "HAOBOOT"), part(3, "Apple_HFS", "HAO")},
		mounts: map[string]string{"disk4s2": "/Volumes/HAOBOOT", "disk4s3": "/Volumes/HAO"}}
}

func (m *mac) run(ctx context.Context, c call) ([]byte, error) {
	if err := context.Cause(ctx); err != nil {
		return nil, err
	}
	j := strings.Join(c.argv, " ")
	if m.before != nil {
		m.before(j)
	}
	m.ran = append(m.ran, j)
	if err := m.fails[j]; err != nil {
		return nil, &diskio.CommandError{Argv: c.argv, Stderr: "hdiutil: x is deprecated.\n" + err.Error(), Err: errors.New("exit status 1")}
	}
	plist := func(d map[string]any) ([]byte, error) { return coreplist.Encode(d), nil }
	slice := func(dev string) coreplist.Dict {
		for _, p := range m.parts {
			if p.Str("DeviceIdentifier") == dev {
				return p
			}
		}
		return nil
	}
	switch {
	case c.argv[0] == "df":
		out := "Filesystem 512-blocks Used Available Capacity Mounted on\n"
		for _, p := range c.argv[2:] {
			if m.on[p] == "" {
				return nil, errors.New("df: no such file")
			}
			out += m.on[p] + " 1 1 1 1% /\n"
		}
		return []byte(out), nil
	case strings.HasPrefix(j, "diskutil partitionDisk"):
		if m.open {
			m.t.Error("the disk is open while diskutil partitions it: diskutil would fail")
		}
		m.erased = true
		return nil, nil
	case strings.HasPrefix(j, "diskutil unmountDisk"), strings.HasPrefix(j, "diskutil enableOwnership"), strings.HasPrefix(j, "diskutil eject"):
		return nil, nil
	case strings.HasPrefix(j, "diskutil mount"):
		dev := c.argv[len(c.argv)-1]
		if _, set := m.mounts[dev]; !set {
			m.mounts[dev] = "/Volumes/" + slice(dev).Str("VolumeName")
		}
		return nil, nil
	case m.erased && j == "diskutil list -plist disk4":
		var parts []any
		for _, p := range m.parts {
			parts = append(parts, map[string]any(p))
		}
		return plist(map[string]any{"AllDisksAndPartitions": []any{map[string]any{"Partitions": parts}}})
	case m.erased && strings.HasPrefix(j, "diskutil info -plist disk4s"):
		p := maps.Clone(slice(c.argv[3]))
		if p == nil {
			return nil, errors.New("no such disk")
		}
		p["ParentWholeDisk"], p["MountPoint"] = "disk4", m.mounts[c.argv[3]]
		maps.Copy(p, m.changes[c.argv[3]])
		return plist(p)
	}
	out, err := probe.FakeMac().Run(ctx, c.argv...)
	if add := m.changes[c.argv[len(c.argv)-1]]; err == nil && add != nil && c.argv[1] == "info" {
		v, _ := coreplist.Decode(out)
		d := coreplist.AsDict(v)
		maps.Copy(d, add)
		return plist(d)
	}
	return out, err
}

type macDisk struct{ m *mac }

func (d macDisk) answers() error {
	if d.m.gone {
		return errors.New("device not configured")
	}
	return nil
}
func (d macDisk) Close() error { d.m.open = false; return nil }

type macFolder struct {
	m *mac
	v diskio.Volume
}

func (f macFolder) Chown(uid, _ int) error {
	f.m.chowned = append(f.m.chowned, fmt.Sprintf("%s %d", f.v.Device, uid))
	return nil
}
func (f macFolder) Chmod(mode os.FileMode) error {
	f.m.chowned = append(f.m.chowned, fmt.Sprintf("%s %o", f.v.Device, mode))
	return nil
}
func (f macFolder) ownerless() bool { return f.v.Device != "disk4s3" }
func (f macFolder) Close() error    { return nil }

// drives are the root helper's own, on this Mac.
func (m *mac) drives() *drives {
	return &drives{run: m.run, owner: 501, root: true, refuse: confirmed(m.run, home),
		hold:  func(string) (held, error) { m.open = true; return macDisk{m}, nil },
		enter: func(v diskio.Volume) (folder, error) { return macFolder{m, v}, nil },
		pause: func(ctx context.Context, _ time.Duration) error { return context.Cause(ctx) }}
}

// confirm is the request for disk4 as the person confirmed it.
func (m *mac) confirm() *eraseRequest {
	id, err := probe.IdentityOf(m.t.Context(), runner(m.run), "disk4")
	must(m.t, err)
	m.ran = nil
	return &eraseRequest{Disk: "disk4", Expect: id, Minimum: 60 * probe.GB, Sources: []string{kit}, BootMB: 2000}
}

func (m *mac) writes() []string {
	return slices.DeleteFunc(slices.Clone(m.ran), func(j string) bool { return !changes(strings.Fields(j)) })
}

func TestEraseLaysTheDriveOutAndHandsItOver(t *testing.T) {
	m := newMac(t)
	q, d := m.confirm(), m.drives()
	vols, err := d.erase(t.Context(), q)
	must(t, err)
	want := diskio.Volumes{EFI: diskio.Volume{Device: "disk4s1", Mount: "/Volumes/EFI", UUID: "NEW-1"},
		Boot: diskio.Volume{Device: "disk4s2", Mount: "/Volumes/HAOBOOT", UUID: "NEW-2"}, Kit: diskio.Volume{Device: "disk4s3", Mount: "/Volumes/HAO", UUID: "NEW-3"}}
	if vols != want {
		t.Errorf("%+v", vols)
	}
	if got := strings.Join(m.writes(), "\n"); got != `diskutil unmountDisk force /dev/disk4
diskutil partitionDisk /dev/disk4 GPT MS-DOS HAOBOOT 2000M JHFS+ HAO R
diskutil mount -mountOptions noowners disk4s1
diskutil enableOwnership disk4s3` {
		t.Error(got)
	}
	if got := fmt.Sprint(m.chowned); got != "[disk4s3 501 disk4s3 755]" {
		t.Error(got)
	}
	m.ran = nil
	must(t, d.eject(t.Context()))
	if got := strings.Join(m.writes(), "\n"); got != "diskutil unmountDisk /dev/disk4\ndiskutil eject /dev/disk4" {
		t.Error(got)
	}
	if err := d.eject(t.Context()); stopped(t, err).Why != "hao has not erased it" {
		t.Error("ejected twice")
	}
}

// Nothing is written to a drive that is not the confirmed one, and the person is told so.
func TestEraseRefusesAndTouchesNothing(t *testing.T) {
	sw := func(key string, v any) func(*mac, *eraseRequest) {
		return func(m *mac, _ *eraseRequest) { m.changes["disk4"] = coreplist.Dict{key: v} }
	}
	for name, c := range map[string]struct {
		change func(*mac, *eraseRequest)
		why    string
	}{
		"another model":        {sw("MediaName", "Another \"Stick\"\n$(rm)"), "media changed"},
		"another size":         {sw("TotalSize", int64(64*probe.GB)), "size changed"},
		"another bus":          {sw("BusProtocol", "Thunderbolt"), "bus changed"},
		"another port":         {sw("DeviceTreePath", "IODeviceTree:/other"), "path changed"},
		"another volume":       {sw("VolumeUUID", "OTHER"), "partitions changed"},
		"other partitions":     {func(m *mac, q *eraseRequest) { q.Expect.Partitions = []string{"WAS"} }, "partitions changed"},
		"smaller":              {sw("TotalSize", int64(8*probe.GB)), "too small"},
		"a disk image":         {sw("VirtualOrPhysical", "Virtual"), "virtual"},
		"this Mac's":           {func(_ *mac, q *eraseRequest) { q.Disk = "disk0" }, "internal"},
		"synthesized":          {func(_ *mac, q *eraseRequest) { q.Disk = "disk1" }, "virtual"},
		"someone's image":      {func(_ *mac, q *eraseRequest) { q.Disk = "disk3" }, "virtual"},
		"a partition":          {func(_ *mac, q *eraseRequest) { q.Disk = "disk4s1" }, "whole disk"},
		"the running system":   {func(m *mac, _ *eraseRequest) { m.changes["/"] = coreplist.Dict{"DeviceIdentifier": "disk4s2"} }, "running system"},
		"holds the kit":        {func(m *mac, _ *eraseRequest) { m.on[kit] = "/dev/disk4s2" }, "running from"},
		"holds the home":       {func(m *mac, _ *eraseRequest) { m.on[home] = "/dev/disk4s1" }, "running from"},
		"kit is nowhere":       {func(m *mac, _ *eraseRequest) { delete(m.on, kit) }, "did not say"},
		"apfs list fails":      {func(m *mac, _ *eraseRequest) { m.fails["diskutil apfs list -plist"] = errors.New("x") }, "could not be read"},
		"list fails":           {func(m *mac, _ *eraseRequest) { m.fails["diskutil list -plist disk4"] = errors.New("x") }, "could not be read"},
		"nothing about itself": {func(_ *mac, q *eraseRequest) { q.Expect = diskio.Identity{} }, "not described"},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMac(t)
			q := m.confirm()
			c.change(m, q)
			_, err := m.drives().erase(t.Context(), q)
			if s := stopped(t, err); !strings.Contains(s.Why, c.why) || s.Left != untouched {
				t.Errorf("%+v", s)
			}
			if w := m.writes(); len(w) > 0 || m.open {
				t.Errorf("ran %v, open %v", w, m.open)
			}
		})
	}
}

// The drive is pulled out, and at once another disk has its number and looks the same, at each moment before the erase.
func TestADrivePulledOutDuringTheChecksIsNeverErased(t *testing.T) {
	m := newMac(t)
	_, err := m.drives().erase(t.Context(), m.confirm())
	must(t, err)
	all := m.ran[:slices.IndexFunc(m.ran, func(j string) bool { return strings.HasPrefix(j, "diskutil partitionDisk") })]
	for n := range all {
		m := newMac(t)
		q, i := m.confirm(), 0
		m.before = func(string) {
			if i == n {
				m.gone = true
			}
			i++
		}
		_, err := m.drives().erase(t.Context(), q)
		if s := stopped(t, err); s.Left != untouched || !strings.Contains(s.Why, "unplugged") {
			t.Errorf("at %s: %+v", all[n], s)
		}
		if m.erased {
			t.Errorf("at %s: erased", all[n])
		}
	}
}

func TestStoppingAnErase(t *testing.T) {
	for at, left := range map[string]string{
		"diskutil apfs list -plist":                                              untouched,
		"diskutil unmountDisk force /dev/disk4":                                  untouched,
		"diskutil partitionDisk /dev/disk4 GPT MS-DOS HAOBOOT 2000M JHFS+ HAO R": holdsNone,
		"diskutil mount -mountOptions noowners disk4s1":                          holdsNone,
	} {
		m := newMac(t)
		q := m.confirm()
		ctx, cancel := context.WithCancelCause(t.Context())
		m.before = func(j string) {
			if j == at {
				cancel(work.ErrStopped)
			}
		}
		_, err := m.drives().erase(ctx, q)
		if s := stopped(t, err); s.Left != left || !errors.Is(err, work.ErrStopped) || m.erased != (left == holdsNone) {
			t.Errorf("at %s: erased %v, %+v", at, m.erased, s)
		}
	}
}

func TestALayoutThatIsNotTheInstallersIsRefused(t *testing.T) {
	for name, spoil := range map[string]func(*mac){
		"partition missing":   func(m *mac) { m.parts = m.parts[:2] },
		"one more":            func(m *mac) { m.parts = append(m.parts, coreplist.Dict{"DeviceIdentifier": "disk4s4"}) },
		"other name":          func(m *mac) { m.parts[2]["VolumeName"] = "HAO 1" },
		"other order":         func(m *mac) { m.parts[1], m.parts[2] = m.parts[2], m.parts[1] },
		"other disk":          func(m *mac) { m.parts[2]["DeviceIdentifier"] = "disk5s3" },
		"no UUID":             func(m *mac) { m.changes["disk4s2"] = coreplist.Dict{"DiskUUID": ""} },
		"moved to other disk": func(m *mac) { m.changes["disk4s3"] = coreplist.Dict{"ParentWholeDisk": "disk9"} },
		"does not mount":      func(m *mac) { m.mounts["disk4s1"] = "" },
		"mount fails": func(m *mac) {
			m.fails["diskutil mount -mountOptions noowners disk4s1"] = errors.New("Volume on disk4s1 failed to mount")
		},
	} {
		m := newMac(t)
		q := m.confirm()
		spoil(m)
		_, err := m.drives().erase(t.Context(), q)
		if s := stopped(t, err); s.Left != holdsNone || strings.Contains(s.Why, "deprecated") {
			t.Errorf("%s: %+v", name, s)
		}
	}
}

// macOS can list the new partitions late. The drive is still known when it is ejected.
func TestPartitionsThatAreListedLate(t *testing.T) {
	m := newMac(t)
	q, d, all := m.confirm(), m.drives(), m.parts
	lists := 0
	m.before = func(j string) {
		if m.erased && j == "diskutil list -plist disk4" {
			lists++
			m.parts = all[:min(lists, len(all))]
		}
	}
	_, err := d.erase(t.Context(), q)
	must(t, err)
	must(t, d.eject(t.Context()))
}

// /Volumes/HAO can be taken: then the volume is elsewhere, and that is where it is used.
func TestAVolumeThatMountsElsewhereIsUsedThere(t *testing.T) {
	m := newMac(t)
	q := m.confirm()
	m.mounts["disk4s3"] = "/Volumes/HAO 1"
	vols, err := m.drives().erase(t.Context(), q)
	must(t, err)
	if vols.Kit.Mount != "/Volumes/HAO 1" {
		t.Errorf("%+v", vols.Kit)
	}
}

func TestOpenVolumeAsksWhatItOpened(t *testing.T) {
	if _, err := openVolume(diskio.Volume{Device: "disk4s3", Mount: "/private/tmp"}); err == nil || !strings.Contains(err.Error(), "another volume") {
		t.Error(err)
	}
	link := t.TempDir() + "/link"
	must(t, os.Symlink("/", link))
	if _, err := openVolume(diskio.Volume{Device: "disk4s3", Mount: link}); err == nil {
		t.Error("followed a link")
	}
}

func TestEjectOnlyWhatWasErased(t *testing.T) {
	m := newMac(t)
	q, d := m.confirm(), m.drives()
	if err := d.eject(t.Context()); stopped(t, err).Why != "hao has not erased it" || len(m.ran) > 0 {
		t.Error(err, m.ran)
	}
	_, err := d.erase(t.Context(), q)
	must(t, err)
	m.ran, m.parts[2]["DiskUUID"] = nil, "ANOTHER"
	if err := d.eject(t.Context()); !strings.Contains(stopped(t, err).Why, "no longer there") || len(m.writes()) > 0 {
		t.Error(err, m.ran)
	}
	d.release()
	if len(m.writes()) > 0 {
		t.Error("released another drive", m.ran)
	}
	m.parts[2]["DiskUUID"] = "NEW-3"
	m.fails["diskutil unmountDisk /dev/disk4"] = errors.New("disk4 was dissented by PID 12 (mds)")
	err = d.eject(t.Context())
	if s := stopped(t, err); !strings.Contains(s.Why, "dissented") || len(m.writes()) != ejectTries || strings.Contains(strings.Join(m.ran, " "), "force") {
		t.Errorf("%+v %v", s, m.writes())
	}
	delete(m.fails, "diskutil unmountDisk /dev/disk4")
	m.ran = nil
	d.release() // the app went away
	if got := m.writes(); !slices.Equal(got, []string{"diskutil unmountDisk /dev/disk4"}) {
		t.Error(got)
	}
}
