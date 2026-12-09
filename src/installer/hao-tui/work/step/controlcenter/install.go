package controlcenter

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// Result is what Install did. Facts is nil when the program already had the guards and nothing was written.
type Result struct {
	Facts *Facts
	Lines []string // what the Python printed
}

func stopped(what string, err error) error {
	return &work.Stop{What: "Control Center did not get its transition guards", Why: what, Left: "nothing was written",
		Do: []string{"Build with the macOS 27.2.1 (26B131) files and the hao-runtime payload this release names"}, Err: err}
}

// plain reads the file NAME of ROOT, which must be a plain file itself: a link, a folder or nothing there is refused.
func plain(root *os.Root, name string) ([]byte, error) {
	st, err := root.Lstat(name)
	if err != nil || !st.Mode().IsRegular() {
		return nil, fmt.Errorf("cc-guards: %s is missing or a link; nothing written", name)
	}
	return root.ReadFile(name)
}

// writeInPlace makes DATA the whole content of NAME, in place as hao-runtime embedded it: the same inode, so mode,
// owner and flags stay. Never through a link.
func writeInPlace(ctx context.Context, rep *work.Report, root *os.Root, name string, data []byte) error {
	st, err := root.Lstat(name)
	if err != nil || !st.Mode().IsRegular() {
		return fmt.Errorf("cc-guards: %s is not a plain file; nothing written", name)
	}
	if err = context.Cause(ctx); err != nil {
		return err
	}
	f, err := root.OpenFile(name, os.O_WRONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	var w io.Writer = f
	if rep != nil {
		rep.Phase("Writing Control Center", int64(len(data)))
		w = rep.Writer(f)
	}
	// Not interrupted once begun: the file is rewritten in place, and half of it would be no program.
	if _, err = w.Write(data); err != nil {
		return err
	}
	if err = f.Truncate(int64(len(data))); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	return f.Close()
}

// Install gives the ControlCenter of the System SYS its guards, from Apple's original at the same path of ORIGINAL (the
// build's pristine System), and writes the record: at RECORD when it is not empty, else inside SYS. It refuses unless
// the original is the pinned 26B131 file, the installed file is exactly Apple's slices with hao-runtime's stub that
// names Apple's arm64e slice, and every signature reads back as made. A refusal writes nothing; a second run on a
// guarded program writes nothing.
func Install(ctx context.Context, rep *work.Report, sys, original *os.Root, record string) (*Result, error) {
	target, err := plain(sys, Path)
	if err != nil {
		return nil, stopped(err.Error(), err)
	}
	info, err := plain(sys, Contents+"/Info.plist")
	if err != nil {
		return nil, stopped(err.Error(), err)
	}
	seal, err := plain(sys, Contents+"/_CodeSignature/CodeResources")
	if err != nil {
		return nil, stopped(err.Error(), err)
	}
	apple, err := original.ReadFile(Path)
	if err != nil {
		return nil, stopped("Apple's original Control Center cannot be read", err)
	}
	workDir, err := os.MkdirTemp("", "control-center-guards.")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(workDir)
	out, facts, err := Make(ctx, target, apple, info, seal, workDir)
	if err != nil {
		var refused Refused
		if !errors.As(err, &refused) {
			return nil, err
		}
		if already(target, apple) {
			return &Result{Lines: []string{fmt.Sprintf("cc-guards: %s already has the guards (%s); nothing written", Path, refused)}}, nil
		}
		return nil, stopped(fmt.Sprintf("cc-guards: refused: %s; nothing written", refused), err)
	}
	if err = writeInPlace(ctx, rep, sys, Path, out); err != nil {
		return nil, err
	}
	back, err := sys.ReadFile(Path)
	if err != nil || work.SHA256(back) != facts.SHA256 {
		return nil, &work.Stop{What: "Control Center does not read back as written", Left: "its program in the image is incomplete",
			Do: []string{"Build the image again"}, Err: err}
	}
	if record != "" {
		if st, err := os.Lstat(record); err == nil && st.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("cc-guards: %s is a link; no record written", record)
		}
		if err = os.WriteFile(record, facts.JSON(), 0644); err != nil {
			return nil, err
		}
		if err = os.Chmod(record, 0644); err != nil {
			return nil, err
		}
	} else {
		if st, err := sys.Lstat(Record); err == nil && st.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("cc-guards: %s is a link; no record written", Record)
		}
		if err = sys.WriteFile(Record, facts.JSON(), 0644); err != nil {
			return nil, err
		}
		if err = sys.Chmod(Record, 0644); err != nil {
			return nil, err
		}
	}
	return &Result{Facts: facts, Lines: facts.Lines()}, nil
}
