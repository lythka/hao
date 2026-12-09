package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/install"
)

func (f *flags) installCommand() *cobra.Command {
	var o install.Options
	var logFmt string
	var quiet, verbose, showEdits bool

	cmd := &cobra.Command{
		Use:          "install [DISK]",
		Short:        "install macOS 27 on this Mac",
		SilenceUsage: true,
		Args:         cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				o.Disk = args[0]
			}
			o.Top = f.resolveTopForKit(o.Kit)
			w := cmd.OutOrStdout()
			isJSON := strings.EqualFold(logFmt, "json")
			emit := func(ev string, fields map[string]any) {
				if !isJSON {
					return
				}
				m := map[string]any{"ev": ev}
				for k, v := range fields {
					m[k] = v
				}
				b, _ := json.Marshal(m)
				fmt.Fprintln(w, string(b))
			}
			o.OnLog = func(level work.Level, text string) {
				if isJSON {
					emit("log", map[string]any{"level": level, "text": text})
					return
				}
				if quiet && level == work.Info && !strings.HasPrefix(text, "Installed ") && !strings.HasPrefix(text, "Restarting ") && !strings.HasPrefix(text, "Press any key") && !strings.HasPrefix(text, "Not restarting") && !strings.HasPrefix(text, "dry run") {
					return
				}
				fmt.Fprintln(w, text)
			}
			inTTY := term.IsTerminal(os.Stdin.Fd())
			if inTTY {
				o.PickDisk = func(drives []engine.Drive, need int64) (string, error) {
					return promptPickDisk(os.Stdin, w, drives, need)
				}
				o.AskConfirm = func(statement, question, word string) (bool, error) {
					return promptConfirm(os.Stdin, w, statement, question, word)
				}
				o.WaitKey = keyWithin
			}
			err := install.Run(cmd.Context(), o)
			if err != nil {
				exitCode = install.CodeOf(err)
				if isJSON {
					var xe *install.ExitError
					if errors.As(err, &xe) {
						emit("stopped", map[string]any{"what": xe.What, "why": xe.Why, "untouched": xe.Left, "code": exitCode})
					} else {
						emit("stopped", map[string]any{"what": err.Error(), "code": exitCode})
					}
					return nil
				}
				printInstallError(cmd.ErrOrStderr(), err)
				return nil
			}
			if isJSON {
				emit("done", map[string]any{"disk": engine.Normalize(o.Disk)})
			}
			return nil
		},
	}

	fl := cmd.Flags()
	fl.StringVar(&o.Kit, "kit", "", "staged installation kit directory (e.g. /Volumes/HAO/kit)")
	fl.StringVar(&o.Assembly, "assembly", "", "assembly name or path")
	fl.StringVar(&o.Profile, "profile", "", "profile file from hao detect or image profile name (e.g. generic)")
	fl.StringVar(&o.Model, "model", "", "Mac model identifier (e.g. MacBookPro9,2)")
	fl.StringVar(&o.Confirm, "confirm", "", "typed confirmation word (ERASE or RESUME)")
	fl.StringVar(&o.Resume, "resume", "", "continue a failed install from its saved work folder")
	fl.StringVar(&o.FromBundle, "from-bundle", "", "install from an image bundle: a folder, or an image server's http://HOST:PORT/v1/images/ID")
	fl.BoolVar(&o.BuildOnDrive, "build-on-drive", false, "build macOS 27 onto the installer drive first, then install")
	fl.BoolVar(&o.DryRun, "dry-run", false, "check the Mac and disk and show the plan; write nothing")
	fl.BoolVar(&o.Unproven, "unproven", false, "continue on a Mac hao has not proven (kept in install record)")
	fl.BoolVar(&o.NoRestart, "no-restart", false, "stay in Recovery after installation instead of restarting")
	fl.StringVar(&o.Work, "work", "", "work folder for the assembly")
	fl.StringVar(&o.Local, "local", "", "local staging folder for the assembly")
	fl.StringVar(&o.VolGroup, "volgroup", "", "path to the volgroup helper")
	fl.StringVar(&o.FL, "fl", "", "path to the fl firmlink helper")
	fl.StringVar(&o.SSDInstall, "ssdinstall", "", "path to ssdinstall")
	fl.BoolVar(&quiet, "quiet", false, "progress and questions only")
	fl.BoolVarP(&verbose, "verbose", "v", false, "show extra detail")
	fl.BoolVar(&showEdits, "show-edits", false, "show edits")
	fl.StringVar(&logFmt, "log", "", "output format (json)")
	return cmd
}

func (f *flags) resolveTopForKit(kit string) string {
	if f.top != "" {
		if abs, err := filepath.Abs(f.top); err == nil {
			return abs
		}
		return f.top
	}
	if stick := os.Getenv("HAO_STICK"); stick != "" {
		if d := filepath.Join(stick, "hao"); isHaoTop(d) {
			return d
		}
	}
	if kit != "" {
		if abs, err := filepath.Abs(kit); err == nil {
			if d := filepath.Join(filepath.Dir(abs), "hao"); isHaoTop(d) {
				return d
			}
		}
	}
	return findTop()
}

func promptPickDisk(r io.Reader, w io.Writer, drives []engine.Drive, _ int64) (string, error) {
	fmt.Fprintln(w, "Which disk should macOS 27 be installed on? Everything on it will be erased.")
	var eligible []engine.Drive
	for _, d := range drives {
		if d.Refusal != "" {
			fmt.Fprintf(w, "  -  %s  (%s)\n", d.Label(), d.Refusal)
			continue
		}
		eligible = append(eligible, d)
		fmt.Fprintf(w, "  %d) %s\n", len(eligible), d.Label())
	}
	if len(eligible) == 0 {
		return "", errors.New("no eligible disk")
	}
	sc := bufio.NewScanner(r)
	for {
		fmt.Fprintf(w, "Choose [1-%d]: ", len(eligible))
		if !sc.Scan() {
			return "", errors.New("no disk chosen")
		}
		n, err := strconv.Atoi(strings.TrimSpace(sc.Text()))
		if err == nil && n >= 1 && n <= len(eligible) {
			return eligible[n-1].ID, nil
		}
		fmt.Fprintln(w, "Enter a number from the list.")
	}
}

func promptConfirm(r io.Reader, w io.Writer, statement, question, word string) (bool, error) {
	fmt.Fprintln(w)
	fmt.Fprintln(w, statement)
	fmt.Fprintln(w)
	fmt.Fprintf(w, "%s\nType %s to continue: ", question, word)
	sc := bufio.NewScanner(r)
	if !sc.Scan() {
		return false, nil
	}
	return strings.TrimSpace(sc.Text()) == word, nil
}

func printInstallError(w io.Writer, err error) {
	var xe *install.ExitError
	if errors.As(err, &xe) {
		fmt.Fprintln(w, "hao install:", xe.What)
		if xe.Why != "" {
			fmt.Fprintln(w, "  why:", xe.Why)
		}
		if xe.Left != "" {
			fmt.Fprintln(w, "  state:", xe.Left)
		}
		for _, d := range xe.Do {
			fmt.Fprintln(w, "  try:", d)
		}
		return
	}
	fmt.Fprintln(w, "hao install:", err)
}

// keyWithin reports whether any key is pressed on stdin within SECONDS without requiring Return.
func keyWithin(seconds int) bool {
	fd := int(os.Stdin.Fd())
	old, err := unix.IoctlGetTermios(fd, unix.TIOCGETA)
	if err != nil {
		return false
	}
	raw := *old
	raw.Lflag &^= unix.ICANON | unix.ECHO
	raw.Cc[unix.VMIN] = 1
	raw.Cc[unix.VTIME] = 0
	if err := unix.IoctlSetTermios(fd, unix.TIOCSETA, &raw); err != nil {
		return false
	}
	defer func() { _ = unix.IoctlSetTermios(fd, unix.TIOCSETA, old) }()
	fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	n, err := unix.Poll(fds, seconds*1000)
	if err != nil || n <= 0 {
		return false
	}
	var buf [64]byte
	_, _ = unix.Read(fd, buf[:])
	return true
}
