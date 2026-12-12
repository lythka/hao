package installer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/core/work"
	diskimg "github.com/lythka/hao/disk/image"
	"github.com/lythka/hao/plan/recipe"
	"github.com/lythka/hao/plan/sys"
	"howett.net/plist"
)

// recoveryFiles prepares the unprivileged inputs to the image writer. The
// private checked image is also the source the writer receives.
func (j *job) recoveryFiles(ctx context.Context, rep *work.Report) (string, *recipe.Split, error) {
	dir := filepath.Join(j.dir, "recovery")
	if err := os.Mkdir(dir, 0700); err != nil {
		return "", nil, err
	}
	base := filepath.Join(dir, "BaseSystem.dmg")
	row, ok := j.tree.Find("tahoe_basesystem")
	if !ok || len(row.SHA256) != 64 {
		return "", nil, errors.New("the Recovery image has no checksum")
	}
	if err := recipe.StageRow(ctx, j.Top, row, base, rep.Add); err != nil {
		return "", nil, err
	}
	donor, ok := j.tree.Find("kdk")
	if !ok || len(donor.SHA256) != 64 {
		return "", nil, errors.New("the Kernel Debug Kit has no checksum")
	}
	if err := donor.Check(ctx, rep.Add); err != nil {
		return "", nil, err
	}
	kdkView, err := diskimg.OpenReadOnlyView("kdk", j.kdk)
	if err != nil {
		return "", nil, err
	}
	defer kdkView.Close()
	if _, err := producer.Default().Run(ctx, producer.OpDonorKDKCheck, producer.Request{
		Views:    map[string]artifact.View{"kdk": kdkView},
		Settings: producer.KDKCheckSettings{DonorName: filepath.Base(donor.Path)},
	}); err != nil {
		return "", nil, err
	}
	var edits recipe.Edits = recipe.SpecEdits{} // older releases keep their recipe sources in the extracted kit
	if j.set != nil && j.set.SourceKit != nil {
		e, err := j.signedEdits(ctx)
		if err != nil {
			return "", nil, err
		}
		edits = e
	}
	tree, err := recipe.Open(j.Top)
	if err != nil {
		return "", nil, err
	}
	packs, err := tree.RecoveryPacks(j.mac)
	if err != nil {
		return "", nil, err
	}
	set := filepath.Join(dir, "recovery-set.txt")
	if err := tree.RecoverySet(packs, set); err != nil {
		return "", nil, err
	}
	c := recipe.Config{Tree: tree, Set: set, Target: j.mac, Donor: j.record.DonorBuild, Packs: packs, Edits: edits,
		BaseRoot: filepath.Join(dir, "base"), Out: filepath.Join(dir, "overlay"), Expanded: map[string]string{"kdk": j.kdk}}
	if err := os.Mkdir(c.BaseRoot, 0700); err != nil {
		return "", nil, err
	}
	err = withBaseSystem(ctx, j.Host, base, c.BaseRoot, func() error {
		res, err := recipe.Make(ctx, rep, c)
		if err != nil {
			return err
		}
		for _, o := range res.Report {
			if o.Outcome != "made" {
				rep.Log(work.Info, fmt.Sprintf("%s: %s (%s)", o.Path, o.Outcome, o.Reason))
			}
		}
		return res.Refused("the installer's Recovery files could not be made")
	})
	if err != nil {
		return "", nil, err
	}
	split, err := tree.SplitEFI(c.Out)
	if err != nil {
		return "", nil, err
	}
	var esp *string
	if split.ESP != "" {
		esp = &split.ESP
	}
	record := struct {
		Overlays []string `json:"overlays"`
		Kexts    *string  `json:"kexts"`
		Order    []string `json:"order"`
		Grow     string   `json:"grow"`
	}{split.Overlays, esp, split.Kexts, "3200m"}
	data, err := json.MarshalIndent(record, "", " ")
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "recovery.json"), append(data, '\n'), 0600)
	}
	return base, split, err
}

var imageDevice = regexp.MustCompile(`^/dev/disk[0-9]+$`)

// The image can have multiple volumes. Query only its attachment's devices,
// and detach its whole disk even when selection, mounting or assembly fails.
func withBaseSystem(ctx context.Context, host engine.Host, image, mount string, fn func() error) (err error) {
	if err := context.Cause(ctx); err != nil {
		return err
	}
	attach, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	out, err := host.Run(attach, "hdiutil", "attach", "-readonly", "-nomount", "-nobrowse", "-noverify", "-plist", image)
	cancel()
	if err != nil {
		return err
	}
	var result struct {
		Entities []struct {
			Dev string `plist:"dev-entry"`
		} `plist:"system-entities"`
	}
	if _, err := plist.Unmarshal(out, &result); err != nil {
		return err
	}
	whole := ""
	for _, e := range result.Entities {
		if imageDevice.MatchString(e.Dev) {
			whole = e.Dev
			break
		}
	}
	if whole == "" {
		return errors.New("the Recovery image did not report its attached disk")
	}
	defer func() {
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		_, detachErr := host.Run(clean, "hdiutil", "detach", whole)
		err = errors.Join(err, detachErr)
	}()
	volume := ""
	for _, e := range result.Entities {
		if e.Dev == "" || e.Dev == whole {
			continue
		}
		info, err := host.Run(ctx, "diskutil", "info", "-plist", e.Dev)
		if err != nil {
			if ctx.Err() != nil {
				return context.Cause(ctx)
			}
			continue
		}
		var v struct {
			Name string `plist:"VolumeName"`
		}
		if _, err := plist.Unmarshal(info, &v); err != nil {
			return err
		}
		if v.Name == "macOS Base System" {
			if volume != "" {
				return errors.New("the Recovery image contains multiple macOS Base System volumes")
			}
			volume = e.Dev
		}
	}
	if volume == "" {
		return errors.New("the Recovery image has no macOS Base System volume")
	}
	if _, err := host.Run(ctx, "diskutil", "mount", "readOnly", "-mountPoint", mount, volume); err != nil {
		return err
	}
	return fn()
}
