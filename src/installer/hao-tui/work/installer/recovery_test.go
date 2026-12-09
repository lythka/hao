package installer

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/fetch"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/place"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/write"
	"howett.net/plist"
)

func TestRecoveryMount(t *testing.T) {
	data := func(v any) []byte {
		b, err := plist.Marshal(v, plist.XMLFormat)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	const image = "/private/job/recovery/BaseSystem.dmg"
	const mount = "/private/job/recovery/base"
	var ran []string
	wantErr := errors.New("assembly stopped")
	h := host(func(ctx context.Context, args []string) ([]byte, error) {
		ran = append(ran, strings.Join(args, " "))
		switch ran[len(ran)-1] {
		case "hdiutil attach -readonly -nomount -nobrowse -noverify -plist " + image:
			return data(map[string]any{"system-entities": []map[string]string{
				{"dev-entry": "/dev/disk79"}, {"dev-entry": "/dev/disk80s1"}, {"dev-entry": "/dev/disk80s2"}}}), nil
		case "diskutil info -plist /dev/disk80s1":
			return data(map[string]string{"VolumeName": "macOS Base System"}), nil
		case "diskutil info -plist /dev/disk80s2":
			return data(map[string]string{"VolumeName": "Recovery"}), nil
		case "diskutil mount readOnly -mountPoint " + mount + " /dev/disk80s1", "hdiutil detach /dev/disk79":
			return nil, nil
		}
		t.Fatalf("unexpected command %q", args)
		return nil, nil
	})
	err := withBaseSystem(t.Context(), h, image, mount, func() error { return wantErr })
	if !errors.Is(err, wantErr) || ran[len(ran)-1] != "hdiutil detach /dev/disk79" {
		t.Fatalf("got %v after %v", err, ran)
	}
}

// The real proof stops at the writer boundary, recording precisely which
// source image and overlays would be handed to the privileged process.
type recoveryRecorder struct {
	work.Privileged
	got work.RecoveryRequest
}

func (r *recoveryRecorder) Recovery(_ context.Context, q work.RecoveryRequest, _ *work.Report) error {
	r.got = q
	return nil
}

func TestRealRecoveryFiles(t *testing.T) {
	proof := os.Getenv("HAO_RECOVERY_PROOF")
	if proof == "" {
		t.Skip("set HAO_RECOVERY_PROOF to the private proof description")
	}
	var c struct{ Top, Release, Cache, KDK, Out string }
	b, err := os.ReadFile(proof)
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	rel, err := os.ReadFile(c.Release)
	if err != nil {
		t.Fatal(err)
	}
	set, err := fetch.Read(rel, "")
	if err != nil {
		t.Fatal(err)
	}
	var meta struct {
		Commit string `json:"hao_patcher"`
	}
	if err = json.Unmarshal(rel, &meta); err != nil {
		t.Fatal(err)
	}
	if set.SourceKit == nil {
		t.Fatal("proof requires a signed source kit")
	}
	for _, profile := range []string{"mbp92", "generic"} {
		t.Run(profile, func(t *testing.T) {
			assembly := profile + "-26B131"
			rows, err := place.OpenTree(c.Top, assembly)
			if err != nil {
				t.Fatal(err)
			}
			rec := &recoveryRecorder{}
			j := job{Order: &Order{Hao: Hao{Top: c.Top, Host: engine.System{}, Fetch: fetch.Options{Cache: c.Cache}}, set: set,
				mac: filepath.Join(c.Top, "pipeline", "targets", profile+".json"), record: write.Record{DonorBuild: "25G342", HaoCommit: meta.Commit}},
				tree: rows, root: rec, dir: filepath.Join(c.Out, profile), kdk: c.KDK}
			if err := os.Mkdir(j.dir, 0700); err != nil {
				t.Fatal(err)
			}
			plan := work.Plan{Layers: []work.Layer{{ID: "recovery"}}, Steps: []work.Step{{ID: work.StepRecovery, Layer: "recovery"}}}
			task := work.Begin(t.Context(), plan, func(r *work.Run) error { return r.Step(work.StepRecovery, j.recovery) })
			for range task.Events() {
			}
			if err := task.Wait(); err != nil {
				t.Fatal(err)
			}
			x, err := j.extras()
			if err != nil {
				t.Fatal(err)
			}
			if rec.got.BaseSystem != filepath.Join(j.dir, "recovery", "BaseSystem.dmg") || !slices.Equal(rec.got.Overlays, x.Overlays) || rec.got.Out != j.prepared() {
				t.Fatalf("unexpected writer request %+v", rec.got)
			}
		})
	}
}
