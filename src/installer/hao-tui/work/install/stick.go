package install

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/trust"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/write"
)

// StickCheck describes the outcome of checking a USB installer before anything is erased.
type StickCheck struct {
	Checked  bool
	StickDir string
	Problems []write.Problem
}

// CheckStick verifies the USB installer at STICKENV (or KITDIR's parent when it carries stick.json/manifest.json)
// against manifest.json and, when release.json is present, against hao's release keys in TOP.
// Any mismatch stops with ExitIntegrity (4) before any disk is touched.
func CheckStick(ctx context.Context, rep *work.Report, stickEnv, kitDir, top string, now func() time.Time) (StickCheck, error) {
	kitAbs, err := resolvePath(kitDir)
	if err != nil {
		return StickCheck{}, stopErr(ExitIntegrity, "the installation files could not be opened", err.Error(), "nothing was erased")
	}
	var stickDir string
	if stickEnv != "" {
		stickDir, err = resolvePath(stickEnv)
		if err != nil {
			return StickCheck{}, stopErr(ExitIntegrity, "the USB installer could not be opened", err.Error(), "nothing was erased")
		}
		if kitAbs != filepath.Join(stickDir, "kit") {
			return StickCheck{}, stopErr(ExitIntegrity,
				fmt.Sprintf("the installation files %s are not on the USB installer %s", kitAbs, stickDir),
				"", "nothing was erased")
		}
	} else {
		stickDir = filepath.Dir(kitAbs)
		hasStick := existsLstat(filepath.Join(stickDir, "stick.json")) || existsLstat(filepath.Join(stickDir, "manifest.json"))
		if !hasStick {
			return StickCheck{Checked: false}, nil
		}
	}

	keepAwake()

	if now == nil {
		now = time.Now
	}
	trace := openManifestTrace(stickDir, now())
	if trace != nil {
		defer func() {
			_, _ = io.WriteString(trace, "end\n")
			_ = trace.Close()
		}()
	}

	if rep == nil {
		// Lightweight throwaway report if caller did not wire a work.Job.
		return checkStickDirect(ctx, stickDir, top, trace)
	}
	problems, err := write.CheckManifest(ctx, rep, stickDir)
	if err != nil {
		return StickCheck{Checked: true, StickDir: stickDir}, stopErr(ExitIntegrity,
			"the USB installer has changed or is damaged", err.Error(), "nothing was erased",
			"Make the USB installer again, then retry.")
	}
	if len(problems) > 0 {
		if trace != nil {
			for _, p := range problems {
				_, _ = fmt.Fprintf(trace, "problem %s: %s\n", p.Path, p.What)
			}
		}
		return StickCheck{Checked: true, StickDir: stickDir, Problems: problems}, stopErr(ExitIntegrity,
			"the USB installer has changed or is damaged",
			fmt.Sprintf("%s (%d problem(s))", problems[0].String(), len(problems)),
			"nothing was erased",
			"Make the USB installer again, then retry.")
	}
	if err := checkStickRelease(stickDir, top); err != nil {
		return StickCheck{Checked: true, StickDir: stickDir}, err
	}
	return StickCheck{Checked: true, StickDir: stickDir}, nil
}

func checkStickDirect(ctx context.Context, stickDir, top string, trace io.Writer) (StickCheck, error) {
	var res StickCheck
	var checkErr error
	plan := work.Plan{Title: "Checking the USB installer", Steps: []work.Step{{ID: "check-stick", Name: "Checking the USB installer"}}}
	job := work.Begin(ctx, plan, func(r *work.Run) error {
		return r.Step("check-stick", func(sctx context.Context, rep *work.Report) error {
			probs, err := write.CheckManifest(sctx, rep, stickDir)
			if err != nil {
				checkErr = stopErr(ExitIntegrity, "the USB installer has changed or is damaged", err.Error(), "nothing was erased",
					"Make the USB installer again, then retry.")
				return checkErr
			}
			res = StickCheck{Checked: true, StickDir: stickDir, Problems: probs}
			if len(probs) > 0 {
				if trace != nil {
					for _, p := range probs {
						_, _ = fmt.Fprintf(trace, "problem %s: %s\n", p.Path, p.What)
					}
				}
				checkErr = stopErr(ExitIntegrity, "the USB installer has changed or is damaged",
					fmt.Sprintf("%s (%d problem(s))", probs[0].String(), len(probs)), "nothing was erased",
					"Make the USB installer again, then retry.")
				return checkErr
			}
			if err := checkStickRelease(stickDir, top); err != nil {
				checkErr = err
				return err
			}
			return nil
		})
	})
	for range job.Events() {
	}
	_ = job.Wait()
	return res, checkErr
}

// checkStickRelease verifies release.json signature and release_sha256 cross-check with stick.json when present.
func checkStickRelease(stickDir, top string) error {
	var stickMeta struct {
		ReleaseSHA256 *string `json:"release_sha256"`
	}
	if b, err := os.ReadFile(filepath.Join(stickDir, "stick.json")); err == nil {
		_ = json.Unmarshal(b, &stickMeta)
	}
	relPath := filepath.Join(stickDir, "release.json")
	relExists := existsLstat(relPath)
	if stickMeta.ReleaseSHA256 != nil && *stickMeta.ReleaseSHA256 != "" && !relExists {
		return stopErr(ExitIntegrity, "the USB installer is missing release.json",
			"stick.json names a release but release.json is not present", "nothing was erased",
			"Make the USB installer again, then retry.")
	}
	if !relExists {
		return nil
	}
	data, err := os.ReadFile(relPath)
	if err != nil {
		return stopErr(ExitIntegrity, "the USB installer's release.json cannot be read", err.Error(), "nothing was erased")
	}
	sum := sha256.Sum256(data)
	hexSum := hex.EncodeToString(sum[:])
	if stickMeta.ReleaseSHA256 != nil && *stickMeta.ReleaseSHA256 != "" && *stickMeta.ReleaseSHA256 != hexSum {
		return stopErr(ExitIntegrity, "the USB installer's release.json does not match stick.json",
			fmt.Sprintf("sha256 %s, want %s", hexSum, *stickMeta.ReleaseSHA256), "nothing was erased",
			"Make the USB installer again, then retry.")
	}
	if top != "" {
		keys, err := trust.Load(top)
		if err == nil {
			signed, err := keys.Release(relPath)
			if err != nil {
				return stopErr(ExitIntegrity, "the USB installer's release signature did not verify", err.Error(), "nothing was erased",
					"Make the USB installer again, then retry.")
			}
			_ = signed.Close()
		}
	}
	return nil
}

func openManifestTrace(stickDir string, ts time.Time) *os.File {
	logs := filepath.Join(stickDir, "logs")
	if err := os.MkdirAll(logs, 0o755); err != nil {
		return nil
	}
	name := filepath.Join(logs, "manifest-check-"+ts.Format("20060102-150405")+".txt")
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return nil
	}
	return f
}

func keepAwake() {
	p, err := exec.LookPath("caffeinate")
	if err != nil {
		return
	}
	cmd := exec.Command(p, "-dimsu", "-w", strconv.Itoa(os.Getpid()))
	_ = cmd.Start()
}

func resolvePath(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return real, nil
	}
	return abs, nil
}

func existsLstat(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func fileSHA256(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func isExecutable(p string) bool {
	if p == "" {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0
}

var errNoStick = errors.New("not a stick")
