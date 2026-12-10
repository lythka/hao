package install

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/assemble"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/detect"
)

// IsServerImage reports an image an image server offers (http://HOST:PORT/v1/images/ID, work/netboot), not a folder.
func IsServerImage(s string) bool { return strings.HasPrefix(s, "http://") }

// serverImage is what the server's list says about one image, before the handshake: no image bytes.
type serverImage struct {
	id, name, model string
	size            int64
}

// listed asks the server at the image's URL for its list (GET /v1/images?model=M) and finds the image.
func listed(ctx context.Context, image, model string) (serverImage, error) {
	u, err := url.Parse(image)
	if err != nil || u.Scheme != "http" || path.Dir(u.Path) != "/v1/images" {
		return serverImage{}, fmt.Errorf("%s is not an image server's image (http://HOST:PORT/v1/images/ID)", image)
	}
	id := path.Base(u.Path)
	list := *u
	list.Path, list.RawQuery = "/v1/images", url.Values{"model": {model}}.Encode()
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	q, _ := http.NewRequestWithContext(ctx, http.MethodGet, list.String(), nil)
	a, err := http.DefaultClient.Do(q)
	if err != nil {
		return serverImage{}, fmt.Errorf("the image server did not answer: %w", err)
	}
	defer a.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(a.Body, 1<<20))
	if a.StatusCode != http.StatusOK {
		return serverImage{}, fmt.Errorf("the image server answered %s", a.Status)
	}
	for line := range strings.Lines(string(body)) {
		kv := map[string]string{}
		for f := range strings.SplitSeq(strings.TrimSpace(line), "\t") {
			if k, v, ok := strings.Cut(f, "="); ok {
				kv[k] = v
			}
		}
		if kv["id"] == id {
			size, _ := strconv.ParseInt(kv["size"], 10, 64)
			return serverImage{id, kv["name"], kv["model"], size}, nil
		}
	}
	return serverImage{}, fmt.Errorf("the image server offers no image %s for a %s", id, model)
}

// thisModel is the Mac's Model Identifier, from the profile when hao's files are here, else from the Mac itself.
func thisModel(ctx context.Context, o Options, profile *detect.Profile) (string, error) {
	if profile != nil && profile.Model != "" {
		return profile.Model, nil
	}
	out, err := o.host().Run(ctx, "sysctl", "-n", "hw.model")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// InstallFromServer installs the image at the server URL IMAGE onto a chosen disk: the handshake and the stream are
// ssdinstall's (the code is shown on both Macs, and the build Mac's user confirms it there); before anything is written the
// IMAGE and FINISH.json the code was computed from are checked here as a folder's are (CheckBundle), and the disk is
// checked again; then the finish and the restart. It needs no hao files beside the app: without them the Mac's model is
// the Mac's own.
func InstallFromServer(ctx context.Context, o Options, image string, profile *detect.Profile, sources []string) error {
	o.Host = o.host() // the disk checks below take o.Host itself: nil in a Recovery with no hao files
	model, err := thisModel(ctx, o, profile)
	if err != nil || model == "" {
		return stopErr(ExitFailed, "this Mac's model could not be read", fmt.Sprint(err), "nothing was written")
	}
	if profile == nil {
		profile = &detect.Profile{Model: model}
	}
	im, err := listed(ctx, image, model)
	if err != nil {
		return stopErr(ExitFailed, "the image could not be found on the server", err.Error(), "nothing was written",
			"Check the cable and that the build Mac still serves the image in hao's NetBoot pane.")
	}
	o.log(work.Info, fmt.Sprintf("The server offers %s (%s, %.1f GB) for a %s.", im.name, im.id, float64(im.size)/1e9, model))
	if o.DryRun {
		o.log(work.Info, "dry run: the server offers the image; nothing was written")
		return nil
	}
	euid := o.euid()
	tool := FindSSDInstall(o.SSDInstall, o.stickDir(), euid, o.env())
	if tool == "" {
		return stopErr(ExitFailed, "this installer has no disk writer",
			"macOS 27 is written to the disk by ssdinstall, which is not here", "nothing was written",
			"pass --ssdinstall PATH")
	}
	if euid != 0 {
		return stopErr(ExitRefused, "installing macOS 27 needs root", "not running as root", "nothing was written")
	}
	disk, policy, ident, err := chooseDisk(ctx, o, im.size, sources)
	if err != nil {
		return err
	}
	stmt, err := statement(o)
	if err != nil {
		return err
	}
	label := fmt.Sprintf("%s  %s %.1f GB", disk, ident.Media, float64(ident.Size)/1e9)
	question := fmt.Sprintf("Install %s from the build Mac on %s? Everything on it will be erased.", im.name, label)
	if err := confirmAction(o, stmt, question, "ERASE"); err != nil {
		return err
	}
	if why := engine.Recheck(ctx, o.Host, disk, ident, policy, im.size, sources...); why != "" {
		return stopErr(ExitDisk, fmt.Sprintf("/dev/%s was not erased: %s", disk, why), "", "nothing was written to any disk")
	}
	meta, err := os.MkdirTemp("", "hao-image-")
	if err != nil {
		return stopErr(ExitFailed, "hao has no folder to work in", err.Error(), "nothing was written")
	}
	defer os.RemoveAll(meta)
	argv := []string{tool, "install", image, "/dev/" + disk, "--meta-out", meta, "--model", model}
	if policy == engine.External {
		argv = append(argv, "--external")
	}
	var finish *assemble.FinishManifest
	// ssdinstall asks before it writes: by then the IMAGE the code was computed from and its FINISH.json are in META
	answer := func(name string) (string, error) {
		_, f, err := CheckBundle(meta, profile)
		if err != nil {
			return "", err
		}
		if why := engine.Recheck(ctx, o.Host, disk, ident, policy, im.size, sources...); why != "" {
			return "", stopErr(ExitDisk, fmt.Sprintf("/dev/%s was not erased: %s", disk, why), "", "nothing was written to any disk")
		}
		finish = f
		return name, nil
	}
	if err := streamInstall(ctx, o, argv, disk, answer); err != nil {
		return err
	}
	exe, _ := os.Executable()
	fin := &assemble.Finisher{Runner: o.runner(), Disk: disk, FL: FindFL(o.FL, o.Kit, exe, euid, o.env())}
	blessed, err := runFinish(ctx, o, fin, finish)
	if err != nil {
		return err
	}
	return finishAndRestart(ctx, o, disk, !o.NoRestart && blessed && (finish == nil || finish.Restart))
}

// chooseDisk is the disk named with --disk, or the one the person picks, with its policy and identity, refused as
// InstallBundle refuses it.
func chooseDisk(ctx context.Context, o Options, need int64, sources []string) (string, engine.Policy, engine.Identity, error) {
	disk := engine.Normalize(o.Disk)
	if disk == "" {
		cands, err := bundleDiskCandidates(ctx, o.Host, need, sources)
		if err != nil {
			return "", "", engine.Identity{}, stopErr(ExitDisk, "disks could not be listed", err.Error(), "nothing was written")
		}
		if o.PickDisk == nil {
			return "", "", engine.Identity{}, stopErr(ExitDisk, "no disk named", "", "nothing was written", "name the whole disk: /dev/diskN")
		}
		picked, err := o.PickDisk(cands, need)
		if err != nil {
			return "", "", engine.Identity{}, stopErr(ExitFailed, "no disk chosen", err.Error(), "nothing was written")
		}
		disk = engine.Normalize(picked)
	}
	policy, err := diskPolicyOf(ctx, o.Host, disk)
	if err != nil {
		return "", "", engine.Identity{}, stopErr(ExitDisk, fmt.Sprintf("/dev/%s may not be erased", disk), err.Error(), "nothing was written")
	}
	if why := engine.Refusal(ctx, o.Host, disk, policy, need, sources...); why != "" {
		return "", "", engine.Identity{}, stopErr(ExitDisk, fmt.Sprintf("/dev/%s may not be erased: %s", disk, why),
			"hao erases only a disk it can tell is the one you mean", "nothing was written to any disk")
	}
	ident, err := engine.IdentityOf(ctx, o.Host, disk)
	if err != nil {
		return "", "", engine.Identity{}, stopErr(ExitDisk, fmt.Sprintf("/dev/%s identity could not be read", disk), err.Error(), "nothing was written")
	}
	return disk, policy, ident, nil
}

// statement is the reduced-security statement: the hao files' own, or the copy beside the app when only the app is here.
func statement(o Options) (string, error) {
	stmt, err := SecurityStatement(o.Top)
	if err == nil {
		return stmt, nil
	}
	if exe, xerr := os.Executable(); xerr == nil {
		if b, rerr := os.ReadFile(filepath.Join(filepath.Dir(exe), "security-statement.txt")); rerr == nil {
			if text := strings.Join(strings.Fields(string(b)), " "); text != "" {
				return text, nil
			}
		}
	}
	return "", err
}

// streamInstall runs ssdinstall ARGV and reads its lines as they come: the code is shown at once, progress as it goes, and
// its question before the erase is answered with ANSWER's word, or refused with "no" (ssdinstall then writes nothing).
func streamInstall(ctx context.Context, o Options, argv []string, disk string, answer func(name string) (string, error)) error {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LC_ALL=C"}
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return stopErr(ExitFailed, "the disk writer did not start", err.Error(), "nothing was written")
	}
	var lastErr string
	var refused error
	shown := time.Time{}
	sc := bufio.NewScanner(out)
	for sc.Scan() {
		word, rest, _ := strings.Cut(strings.TrimSpace(sc.Text()), " ")
		switch word {
		case "CODE":
			o.log(work.Info, "The code is "+rest+". Answer yes on the build Mac only if it shows the same six digits.")
		case "ASK":
			name, ok := strings.CutPrefix(rest, "erase ")
			reply, err := "", errors.New("ssdinstall asked "+rest)
			if ok {
				reply, err = answer(name)
			}
			if err != nil {
				refused, reply = err, "no"
			}
			_, _ = io.WriteString(in, reply+"\n")
		case "STEP":
			o.log(work.Info, "ssdinstall step: "+rest)
		case "PROGRESS":
			if f := strings.Fields(rest); len(f) == 3 && time.Since(shown) > 5*time.Second {
				done, _ := strconv.ParseInt(f[1], 10, 64)
				total, _ := strconv.ParseInt(f[2], 10, 64)
				if total > 0 {
					o.log(work.Info, fmt.Sprintf("%s %.1f of %.1f GB", f[0], float64(done)/1e9, float64(total)/1e9))
					shown = time.Now()
				}
			}
		case "ERROR":
			lastErr = rest
			o.log(work.Error, rest)
		case "INFO", "DONE":
			o.log(work.Info, rest)
		}
	}
	_ = in.Close()
	err = cmd.Wait()
	if refused != nil {
		return refused
	}
	if err != nil {
		why := "The disk is incomplete and cannot start macOS yet."
		if lastErr != "" {
			why = lastErr + " — " + why
		}
		return &ExitError{Code: ExitFailed, What: fmt.Sprintf("writing macOS 27 to /dev/%s failed", disk), Why: why,
			Do: []string{"Start the install again: the build Mac keeps serving the image."}, Err: err}
	}
	return nil
}
