package install

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/assemble"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/bundle"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/detect"
)

// CheckBundle validates a bundle folder's IMAGE, FINISH.json SHA-256 and schema, and target Mac model match.
// Matches tools/hao/src/waydown.py check_image() + read().
func CheckBundle(bundleDir string, profile *detect.Profile) (map[string]string, *assemble.FinishManifest, error) {
	kv, err := bundle.ReadImage(bundleDir)
	if err != nil {
		return nil, nil, stopErr(ExitFailed, fmt.Sprintf("no macOS image in %s", bundleDir), err.Error(), "nothing was written")
	}
	if kv["format"] != bundle.Format {
		return nil, nil, stopErr(ExitFailed, fmt.Sprintf("%s is not a macOS image this installer reads", bundleDir),
			"format "+kv["format"], "nothing was written")
	}
	finishPath := filepath.Join(bundleDir, "FINISH.json")
	wantHash := kv["sha256.FINISH.json"]
	var finish *assemble.FinishManifest
	data, rerr := os.ReadFile(finishPath)
	if errors.Is(rerr, os.ErrNotExist) {
		if wantHash != "" {
			return nil, nil, stopErr(ExitIntegrity, "the image is incomplete: its finishing instructions are missing",
				"IMAGE names sha256.FINISH.json but FINISH.json is absent", "nothing was written")
		}
	} else if rerr != nil {
		return nil, nil, stopErr(ExitIntegrity, "the image's finishing instructions could not be read", rerr.Error(), "nothing was written")
	} else {
		sum := sha256.Sum256(data)
		gotHash := hex.EncodeToString(sum[:])
		if wantHash == "" || gotHash != wantHash {
			return nil, nil, stopErr(ExitIntegrity, "the image has been changed: its finishing instructions do not match it",
				fmt.Sprintf("FINISH.json sha256 %s, want %s", gotHash, wantHash), "nothing was written")
		}
		finish, err = assemble.ParseFinish(data)
		if err != nil {
			return nil, nil, stopErr(ExitRefused, "this installer cannot finish this image", err.Error(), "nothing was written",
				"use the installer made with the same hao release")
		}
	}
	model := kv["model"]
	if finish != nil && finish.Model != "" {
		model = finish.Model
	}
	if model != "" && profile != nil && profile.Model != "" && model != profile.Model {
		return nil, nil, stopErr(ExitRefused,
			fmt.Sprintf("this macOS 27 image is for a %s, and this Mac is a %s", model, profile.Model),
			"", "nothing was written", "use the installer made for this Mac")
	}
	return kv, finish, nil
}

// InstallBundle writes a verified bundle onto a chosen internal or external disk using ssdinstall,
// runs assemble.Finisher, and optionally restarts.
func InstallBundle(ctx context.Context, o Options, bundleDir string, profile *detect.Profile, sources []string) error {
	meta, finish, err := CheckBundle(bundleDir, profile)
	if err != nil {
		return err
	}
	if o.DryRun {
		o.log(work.Info, "dry run: the image passed every check; nothing was written")
		return nil
	}

	euid := o.euid()
	stickDir := o.stickDir()
	tool := FindSSDInstall(o.SSDInstall, stickDir, euid, o.env())
	if tool == "" {
		return stopErr(ExitFailed, "this installer has no disk writer",
			"macOS 27 is written to the disk by ssdinstall, which this drive does not carry",
			"nothing was written", "make the drive again with create-installer --with-image")
	}
	if euid != 0 {
		return stopErr(ExitRefused, "installing macOS 27 needs root", "not running as root", "nothing was written")
	}

	need, _ := strconv.ParseInt(meta["min_target_size"], 10, 64)
	if need <= 0 {
		need, _ = strconv.ParseInt(meta["size"], 10, 64)
	}
	chunkSize, _ := strconv.ParseInt(meta["chunk_size"], 10, 64)
	allSources := append(append([]string{}, sources...), bundleDir)
	disk := engine.Normalize(o.Disk)
	var policy engine.Policy
	if disk == "" {
		cands, err := bundleDiskCandidates(ctx, o.Host, need, allSources)
		if err != nil {
			return stopErr(ExitDisk, "disks could not be listed", err.Error(), "nothing was written")
		}
		hasEligible := false
		for _, d := range cands {
			if d.Refusal == "" {
				hasEligible = true
				break
			}
		}
		if !hasEligible {
			return stopErr(ExitDisk, "no disk macOS 27 can be installed on",
				fmt.Sprintf("it needs a disk of at least %.0f GB that does not hold the image", float64(need)/1e9),
				"nothing was written")
		}
		if o.PickDisk == nil {
			return stopErr(ExitDisk, "no disk named", "", "nothing was written", "name the whole disk: /dev/diskN")
		}
		picked, err := o.PickDisk(cands, need)
		if err != nil {
			return stopErr(ExitFailed, "no disk chosen", err.Error(), "nothing was written")
		}
		disk = engine.Normalize(picked)
	}
	policy, err = diskPolicyOf(ctx, o.Host, disk)
	if err != nil {
		return stopErr(ExitDisk, fmt.Sprintf("/dev/%s may not be erased", disk), err.Error(), "nothing was written")
	}
	if why := engine.Refusal(ctx, o.Host, disk, policy, need, allSources...); why != "" {
		return stopErr(ExitDisk, fmt.Sprintf("/dev/%s may not be erased: %s", disk, why),
			"hao erases only a disk it can tell is the one you mean", "nothing was written to any disk")
	}
	ident, err := engine.IdentityOf(ctx, o.Host, disk)
	if err != nil {
		return stopErr(ExitDisk, fmt.Sprintf("/dev/%s identity could not be read", disk), err.Error(), "nothing was written")
	}

	stmt, err := SecurityStatement(o.Top)
	if err != nil {
		return err
	}
	label := fmt.Sprintf("%s  %s %.1f GB", disk, ident.Media, float64(ident.Size)/1e9)
	question := fmt.Sprintf("Install macOS 27 on %s? Everything on it will be erased.", label)
	if err := confirmAction(o, stmt, question, "ERASE"); err != nil {
		return err
	}
	if why := engine.Recheck(ctx, o.Host, disk, ident, policy, need, allSources...); why != "" {
		return stopErr(ExitDisk, fmt.Sprintf("/dev/%s was not erased: %s", disk, why),
			"", "nothing was written to any disk")
	}

	if err := runSSDInstall(ctx, o, tool, bundleDir, disk, policy == engine.External, chunkSize); err != nil {
		return err
	}

	exe, _ := os.Executable()
	fl := FindFL(o.FL, o.Kit, exe, euid, o.env())
	fin := &assemble.Finisher{Runner: o.runner(), Disk: disk, FL: fl}
	blessed, err := runFinish(ctx, o, fin, finish)
	if err != nil {
		return err
	}
	shouldRestart := !o.NoRestart && blessed && (finish == nil || finish.Restart)
	return finishAndRestart(ctx, o, disk, shouldRestart)
}

func bundleDiskCandidates(ctx context.Context, host engine.Host, need int64, sources []string) ([]engine.Drive, error) {
	var out []engine.Drive
	for _, pol := range []engine.Policy{engine.Internal, engine.External} {
		ds, err := engine.Drives(ctx, host, pol, need, sources...)
		if err != nil {
			continue
		}
		out = append(out, ds...)
	}
	return out, nil
}

func diskPolicyOf(ctx context.Context, host engine.Host, disk string) (engine.Policy, error) {
	out, err := host.Run(ctx, "diskutil", "info", "-plist", engine.Normalize(disk))
	if err != nil {
		return "", err
	}
	v, err := engine.DecodePlist(out)
	if err != nil {
		return "", err
	}
	info := engine.AsDict(v)
	removable := info.Bool("Removable") || info.Bool("RemovableMedia") || info.Bool("Ejectable")
	if info.Bool("Internal") && !removable {
		return engine.Internal, nil
	}
	return engine.External, nil
}

func runSSDInstall(ctx context.Context, o Options, tool, bundleDir, disk string, external bool, chunkSize int64) error {
	argv := []string{tool, "install", bundleDir, "/dev/" + disk, "--yes"}
	if external {
		argv = append(argv, "--external")
	}
	var outBuf bytes.Buffer
	_, err := o.runner().Run(ctx, assemble.Call{
		Argv: argv,
		Env:  map[string]string{"PATH": "/usr/bin:/bin:/usr/sbin:/sbin", "LC_ALL": "C"},
		Out:  &outBuf,
	})
	var lastErr string
	sc := bufio.NewScanner(&outBuf)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		word, rest, _ := strings.Cut(line, " ")
		switch word {
		case "STEP":
			o.log(work.Info, "ssdinstall step: "+rest)
		case "PROGRESS":
			if f := strings.Fields(rest); len(f) == 3 {
				if done, err1 := strconv.ParseInt(f[1], 10, 64); err1 == nil {
					if total, err2 := strconv.ParseInt(f[2], 10, 64); err2 == nil && chunkSize > 0 && f[0] == "verify" {
						o.log(work.Info, fmt.Sprintf("verify %d/%d chunks", done/chunkSize, (total+chunkSize-1)/chunkSize))
					}
				}
			}
		case "ERROR":
			lastErr = rest
			o.log(work.Error, rest)
		case "INFO", "DONE":
			o.log(work.Info, rest)
		}
	}
	if err != nil {
		why := "The disk is incomplete and cannot start macOS yet."
		if lastErr != "" {
			why = lastErr + " — " + why
		}
		return &ExitError{
			Code: ExitFailed,
			What: fmt.Sprintf("writing macOS 27 to /dev/%s failed", disk),
			Why:  why,
			Do:   []string{"Start the installer again: the image on the drive is kept and is written again."},
			Err:  err,
		}
	}
	return nil
}

func runFinish(ctx context.Context, o Options, fin *assemble.Finisher, m *assemble.FinishManifest) (bool, error) {
	if o.Report != nil {
		return fin.Finish(ctx, o.Report, m)
	}
	var blessed bool
	var ferr error
	plan := work.Plan{Title: "Finishing macOS 27", Steps: []work.Step{{ID: "finish", Name: "Finishing macOS 27"}}}
	job := work.Begin(ctx, plan, func(r *work.Run) error {
		return r.Step("finish", func(sctx context.Context, rep *work.Report) error {
			blessed, ferr = fin.Finish(sctx, rep, m)
			return ferr
		})
	})
	for batch := range job.Events() {
		for _, ev := range batch {
			if l, ok := ev.(work.Line); ok {
				o.log(l.Level, l.Text)
			}
		}
	}
	if err := job.Wait(); err != nil {
		return false, err
	}
	return blessed, nil
}

func finishAndRestart(ctx context.Context, o Options, disk string, restart bool) error {
	if !restart || o.WaitKey == nil {
		o.log(work.Info, fmt.Sprintf("Installed macOS 27 on /dev/%s; restart to use it", disk))
		return nil
	}
	o.log(work.Info, fmt.Sprintf("Installed macOS 27 on /dev/%s", disk))
	o.log(work.Info, "Press any key to stay in Recovery.")
	const seconds = 10
	for left := seconds; left > 0; left-- {
		o.log(work.Info, fmt.Sprintf("Restarting in %d s.", left))
		if o.WaitKey(1) {
			o.log(work.Info, "Not restarting. Restart from the Apple menu when you are ready.")
			return nil
		}
	}
	if _, err := o.runner().Run(ctx, assemble.Call{Argv: []string{"/sbin/reboot"}}); err != nil {
		o.log(work.Warn, "the Mac did not restart: restart it from the Apple menu")
	}
	return nil
}

var _ = io.EOF
