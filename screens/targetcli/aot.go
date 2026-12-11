package targetcli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
)

const aotMarkerFile = "auto-aot.done"

var (
	reAOTBuilt   = regexp.MustCompile(`(?m)^hao-aot: (\d+) programs cached, (\d+) already valid, (\d+) failed, (\d+) listed but not present`)
	reAOTChecked = regexp.MustCompile(`(?m)^hao-aot: (\d+) valid, (\d+) missing, (\d+) stale, (\d+) not checkable, (\d+) listed but not present`)
	reJobRunning = regexp.MustCompile(`(?m)^\s*state = running`)
)

// ErrNeedRoot is returned when a privileged AOT operation is invoked without root.
var ErrNeedRoot = errors.New("root privileges required")

// AOTOptions configures `hao aot`.
type AOTOptions struct {
	Status     bool
	Background bool
	Clear      bool
	CacheDir   string
	LogDir     string
	Launcher   string
	EUID       int
	Run        Runner
}

// AOTResult summarizes one `hao aot` invocation.
type AOTResult struct {
	Mode       string `json:"mode"` // status | build | background | clear
	Cached     int    `json:"cached,omitempty"`
	Valid      int    `json:"valid,omitempty"`
	Missing    int    `json:"missing,omitempty"`
	Stale      int    `json:"stale,omitempty"`
	Unchecked  int    `json:"unchecked,omitempty"`
	Failed     int    `json:"failed,omitempty"`
	Removed    int    `json:"removed,omitempty"`
	JobState   string `json:"job_state,omitempty"`
	JobDetail  string `json:"job_detail,omitempty"`
	Background string `json:"background_log,omitempty"`
}

// AOTJobState reports the state of the system/hao.aot LaunchDaemon and auto-aot.done marker.
func AOTJobState(ctx context.Context, cacheDir string, run Runner) (state, detail string) {
	if run == nil {
		run = SystemRunner
	}
	if out, err := run(ctx, "/bin/launchctl", "print", "system/hao.aot"); err == nil && reJobRunning.MatchString(out) {
		return "running", "building now, at background priority"
	}
	if raw, err := os.ReadFile(filepath.Join(cacheDir, aotMarkerFile)); err == nil {
		return "done", strings.TrimSpace(string(raw))
	}
	return "not yet", "runs after the first start-up, once a user is logged in"
}

// AOTSummary returns a single-line AOT cache summary for `hao status`.
func AOTSummary(ctx context.Context, cacheDir string, run Runner) string {
	if cacheDir == "" {
		cacheDir = DefaultStateDir
	}
	matches, _ := filepath.Glob(filepath.Join(cacheDir, "*.aot"))
	state, detail := AOTJobState(ctx, cacheDir, run)
	if state == "not yet" && len(matches) == 0 {
		return "0 caches · start-up job not yet"
	}
	if state == "not yet" {
		return fmt.Sprintf("%d caches · start-up job not yet", len(matches))
	}
	return fmt.Sprintf("%d caches · start-up job %s (%s)", len(matches), state, detail)
}

// RunAOT executes `hao aot` (build, --status, --background, or --clear).
func RunAOT(ctx context.Context, opt AOTOptions, w io.Writer) (*AOTResult, error) {
	cacheDir := opt.CacheDir
	if cacheDir == "" {
		cacheDir = DefaultStateDir
	}
	logDir := opt.LogDir
	if logDir == "" {
		logDir = DefaultLogDir
	}
	launcher := opt.Launcher
	if launcher == "" {
		if env := os.Getenv("HAO_LAUNCHER"); env != "" {
			launcher = env
		} else {
			launcher = DefaultLauncher
		}
	}
	run := opt.Run
	if run == nil {
		run = SystemRunner
	}

	st, err := os.Stat(launcher)
	if err != nil || st.IsDir() || st.Mode().Perm()&0o111 == 0 {
		return nil, fmt.Errorf("%w: %s", ErrNoRuntime, launcher)
	}

	if opt.Clear {
		if opt.EUID != 0 {
			return nil, fmt.Errorf("%w: run as sudo hao aot --clear", ErrNeedRoot)
		}
		matches, _ := filepath.Glob(filepath.Join(cacheDir, "*.aot"))
		removed := 0
		for _, p := range matches {
			if err := os.Remove(p); err == nil {
				removed++
			}
		}
		_ = os.Remove(filepath.Join(cacheDir, aotMarkerFile))
		if w != nil {
			fmt.Fprintf(w, "removed %d caches from %s\n", removed, cacheDir)
		}
		return &AOTResult{Mode: "clear", Removed: removed}, nil
	}

	if opt.Background {
		if opt.EUID != 0 {
			return nil, fmt.Errorf("%w: run as sudo hao aot --background", ErrNeedRoot)
		}
		if err := os.MkdirAll(logDir, 0o755); err != nil {
			return nil, err
		}
		logPath := filepath.Join(logDir, "aot.log")
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		var cmd *exec.Cmd
		if _, err := os.Stat("/usr/sbin/taskpolicy"); err == nil {
			cmd = exec.Command("/usr/sbin/taskpolicy", "-b", launcher, "--aot")
		} else {
			cmd = exec.Command(launcher, "--aot")
		}
		cmd.Stdout = f
		cmd.Stderr = f
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		if w != nil {
			fmt.Fprintf(w, "building AOT caches in background (log: %s)\n", logPath)
		}
		return &AOTResult{Mode: "background", Background: logPath}, nil
	}

	if opt.Status {
		out, err := run(ctx, launcher, "--aot", "--check")
		res := &AOTResult{Mode: "status"}
		res.JobState, res.JobDetail = AOTJobState(ctx, cacheDir, run)
		if m := reAOTChecked.FindStringSubmatch(out); m != nil {
			res.Valid, _ = strconv.Atoi(m[1])
			res.Missing, _ = strconv.Atoi(m[2])
			res.Stale, _ = strconv.Atoi(m[3])
			res.Unchecked, _ = strconv.Atoi(m[4])
		}
		if w != nil {
			fmt.Fprintf(w, "start-up job  %s · %s\n", res.JobState, res.JobDetail)
			fmt.Fprintf(w, "caches        %d valid, %d missing, %d stale\n", res.Valid, res.Missing, res.Stale)
		}
		if err != nil && res.Valid == 0 && res.Missing == 0 && res.Stale == 0 {
			return res, err
		}
		return res, nil
	}

	if opt.EUID != 0 {
		return nil, fmt.Errorf("%w: run as sudo hao aot", ErrNeedRoot)
	}
	out, err := run(ctx, launcher, "--aot")
	res := &AOTResult{Mode: "build"}
	if m := reAOTBuilt.FindStringSubmatch(out); m != nil {
		res.Cached, _ = strconv.Atoi(m[1])
		res.Valid, _ = strconv.Atoi(m[2])
		res.Failed, _ = strconv.Atoi(m[3])
	}
	if w != nil {
		fmt.Fprintf(w, "%d caches built, %d still valid, %d failed\n", res.Cached, res.Valid, res.Failed)
	}
	if err != nil {
		return res, fmt.Errorf("hao aot build failed: %w", err)
	}
	return res, nil
}
