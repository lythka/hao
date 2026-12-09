package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/tui"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/installer"
)

// minimum is the smallest drive that is accepted: one sold as 64 GB holds 60 to 64 GB.
const minimum = 60 * engine.GB

// imageSize is the size of an image file made in place of a drive: a 64 GB drive's.
const imageSize = 64 * engine.GB

// imageID is what the one "drive" is called when the installer goes into a file.
const imageID = "image"

// maker is the Make flow's side of the engine.
type maker struct {
	hao      installer.Hao
	release  *engine.Release
	data     engine.Data
	mac      engine.ThisMac
	catalog  *engine.Catalog
	models   []engine.Model
	offer    tui.Offer
	image    string // the new file the installer goes into; empty: a drive
	checkout string // the assembly a checkout builds images of (--assembly); empty: a release's app

	mu    sync.Mutex
	order *installer.Order // what the last Brief found out
	of    engine.Choice
}

func newMaker(h installer.Hao, r *engine.Release, mac engine.ThisMac, image string) *maker {
	d := engine.LoadData(h.Top)
	return &maker{hao: h, release: r, data: d, mac: mac, catalog: engine.LoadCatalog(h.Top, r), models: engine.LoadModels(h.Top), image: image,
		offer: tui.Offer{Minimum: minimum, Writes: engine.OnDrive(r, h.Top), Sources: engine.OriginBytes(r), Need: engine.Peak(r, h.Fetch.Cache, h.Top), Minutes: d.Minutes(r)}}
}

func (m *maker) Offer() tui.Offer { return m.offer }

func (m *maker) Macs() []engine.Choice { return engine.MacChoices(m.release, m.data, m.mac) }

func (m *maker) Drivers(model string) []engine.Check {
	for _, x := range m.models {
		if x.ID == model {
			return m.catalog.Support(x)
		}
	}
	return nil
}

func (m *maker) Image(model string) tui.Image {
	r := m.release
	words, _ := m.data.Sizes(model, r.GoldenBuild)
	return tui.Image{Model: model, Mac: m.data.ModelName(model), Layers: work.InstallerLayers, Words: words, Later: work.MadeOnTarget(r),
		Versions: [4]string{m.data.MacOS[r.GoldenBuild], m.data.MacOS[r.DonorBuild]}}
}

func (m *maker) Drives(ctx context.Context) ([]engine.Drive, error) {
	if m.image != "" {
		return []engine.Drive{{ID: imageID, Media: filepath.Base(m.image), Bytes: imageSize}}, nil
	}
	return engine.Drives(ctx, m.hao.Host, engine.External, minimum, m.hao.Sources()...)
}

func (m *maker) Brief(ctx context.Context, c tui.Choices) (tui.Brief, error) {
	if m.checkout != "" {
		return tui.Brief{}, &work.Stop{What: "an installer is made from a release, and this is a checkout", Left: "nothing was erased",
			Do: []string{"Build an image in Images and serve it with NetBoot, or make the installer with a release's hao."}}
	}
	if c.Image != nil {
		return tui.Brief{}, &work.Stop{What: "an installer with a finished image cannot be made yet", Left: "nothing was erased",
			Do: []string{"Serve the image with NetBoot, or quit hao, open it again and make the installer without it."}}
	}
	o, err := m.hao.Order(ctx, c.Mac)
	if err != nil {
		return tui.Brief{}, err
	}
	b := tui.Brief{Mac: c.Mac.Label, MacOS: m.data.MacOSName(o.Release.GoldenBuild), Minutes: m.data.Minutes(o.Release), Statement: m.data.Statement}
	if len(o.Unproven()) > 0 {
		b.Mac = m.data.ModelName(o.Model()) + ", not tried yet"
	}
	b.Files, b.Download = o.Missing()
	var space []engine.Check
	b.Need, b.Free, space = o.Space()
	b.Checks = append(m.checks(ctx), space...)
	b.Target = work.Target{Policy: engine.External, Minimum: minimum, Sources: o.Sources()}
	if m.image != "" {
		b.Target.Image, b.Target.Expect.Size = m.image, imageSize
	} else {
		id, err := engine.IdentityOf(ctx, m.hao.Host, c.Drive.ID)
		if err != nil {
			return b, tui.DriveRefused(c.Drive.ID, err.Error())
		}
		b.Target.Disk, b.Target.Expect = c.Drive.ID, id
	}
	if err := m.Recheck(ctx, b.Target); err != nil {
		return b, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.order, m.of = o, c.Mac
	return b, nil
}

// checks are the doctor's about this Mac and the release. The release's signature was checked before anything was read from it.
func (m *maker) checks(ctx context.Context) []engine.Check {
	var out []engine.Check
	for _, c := range engine.Doctor(m.hao.Host, m.release, m.hao.Top, m.hao.Fetch.Cache, 0, false, engine.TermInfo{}) {
		switch c.Name {
		case "macOS", "chip", "release":
			out = append(out, c.Run(ctx))
		}
	}
	signed := engine.Check{Name: "signature", State: engine.OK, Detail: "signed by hao"}
	if why := m.hao.Signed.Unsigned; why != "" {
		signed = engine.Check{Name: "signature", State: engine.Warn, Detail: "this release is not signed: " + why}
	}
	return append(out, signed)
}

func (m *maker) Recheck(ctx context.Context, t work.Target) error {
	if t.Image != "" {
		if _, err := os.Lstat(t.Image); !errors.Is(err, os.ErrNotExist) {
			return tui.DriveRefused(filepath.Base(t.Image), "there is a file of that name already")
		}
		return nil
	}
	if why := engine.Recheck(ctx, m.hao.Host, t.Disk, t.Expect, t.Policy, t.Minimum, t.Sources...); why != "" {
		return tui.DriveRefused(t.Disk, why)
	}
	return nil
}

func (m *maker) Make(c tui.Choices, t work.Target) tui.Task {
	m.mu.Lock()
	o, of := m.order, m.of
	m.mu.Unlock()
	if o == nil || of != c.Mac { // the app makes only what a Brief said yes to
		return tui.Task{Plan: work.Plan{Title: "Making the installer"}, Work: func(*work.Run) error { return errors.New("a fault in hao: nothing was checked for this Mac") }}
	}
	im := m.Image(o.Model())
	im.Drive = c.Drive
	done := tui.Result{Title: "The USB installer is ready", Facts: []engine.Row{{Label: "Drive", Value: c.Drive.Label()}},
		Next: []string{"Plug the drive into the other Mac.", "Turn it on and hold Option until disks appear.", "Choose EFI Boot. The installer opens by itself."}}
	if t.Image != "" {
		done = tui.Result{Title: "The installer is in the image file", Facts: []engine.Row{{Label: "File", Value: t.Image}}}
	}
	return tui.Task{Plan: o.Plan(), Image: &im, Work: o.Make(t), Leaves: tui.InstallerLeaves, Done: done}
}
