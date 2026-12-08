package installer

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/fetch"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/root"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/trust"
)

// stand is the administrator's part without one: an image file is erased, and BASE stands in for the prepared Recovery.
type stand struct {
	work.Privileged
	base string
}

func (s stand) Recovery(ctx context.Context, q work.RecoveryRequest, rep *work.Report) error {
	for _, o := range q.Overlays {
		if _, err := os.Stat(filepath.Join(o, "manifest.json")); err != nil {
			return err
		}
	}
	in, err := os.Open(s.base)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(q.Out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, rep.Reader(in))
	return errors.Join(err, out.Close())
}

// TestAWholeInstaller makes a whole installer into an image file from a real release, without an administrator: its Recovery
// is Apple's, so it does not start. HAO_INSTALLER_TOP is the unpacked release's kit, HAO_INSTALLER_IMAGE the new file (64 GB,
// about 33 of them written), HAO_INSTALLER_CACHE the download folder; HAO_MIRROR and HAO_BUNDLE as for the app.
func TestAWholeInstaller(t *testing.T) {
	top, image := os.Getenv("HAO_INSTALLER_TOP"), os.Getenv("HAO_INSTALLER_IMAGE")
	if top == "" || image == "" {
		t.Skip("HAO_INSTALLER_TOP and HAO_INSTALLER_IMAGE are not set")
	}
	keys, err := trust.Load(top)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := keys.Release(filepath.Join(top, "tools/hao/release.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer signed.Close()
	h := Hao{Top: top, Signed: signed, Python: filepath.Join(top, "../runtime/python/bin/python3.12"), Fetch: fetch.FromEnv(os.Getenv("HAO_INSTALLER_CACHE")), Host: engine.System{}}
	o, err := h.Order(t.Context(), engine.Choice{Kind: "model", Model: "MacBookPro9,2"})
	if err != nil {
		t.Fatal(err)
	}
	files, bytes := o.Missing()
	need, free, problems := o.Space()
	t.Logf("%d files to download, %s; %s needed, %s free; problems %v", files, engine.HumanSize(bytes), engine.HumanSize(need), engine.HumanSize(free), problems)
	o.admin = func(r *work.Run, _ string, f root.Files) (work.Privileged, error) {
		tree, err := os.Stat(f.Livepatch)
		if err != nil || !tree.Mode().IsRegular() {
			return nil, errors.New("no livepatch.py")
		}
		return stand{root.WithoutHelper(r), os.Getenv("HAO_INSTALLER_BASE")}, nil
	}
	j := work.Begin(t.Context(), o.Plan(), o.Make(work.Target{Policy: engine.External, Minimum: 60 * engine.GB, Image: image, Expect: engine.Identity{Size: 64 * engine.GB}}))
	began := map[work.StepID]time.Time{}
	for batch := range j.Events() {
		for _, e := range batch {
			switch e := e.(type) {
			case work.Start:
				began[e.Step] = e.At
			case work.End:
				t.Logf("%-32s %-7s %7.1f s  %s", e.Step, e.State, e.At.Sub(began[e.Step]).Seconds(), e.Note)
			case work.Line:
				t.Logf("    %s: %.300s", e.Step, e.Text)
			}
		}
	}
	if err := j.Wait(); err != nil {
		var s *work.Stop
		if errors.As(err, &s) {
			t.Logf("%+v", *s)
		}
		t.Fatal(err)
	}
}
