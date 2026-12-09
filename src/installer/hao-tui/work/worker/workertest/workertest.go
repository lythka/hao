// Package workertest is what the tests of work/worker share: the test worker and the broken one, built from
// src/worker/test-worker through src/build, and a job to run a worker in.
package workertest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// Top is the checkout: the folder above this one that holds src/build.
func Top() (string, error) {
	dir, err := os.Getwd()
	for err == nil {
		if _, e := os.Stat(filepath.Join(dir, "src", "build")); e == nil {
			return dir, nil
		}
		if filepath.Dir(dir) == dir {
			err = errors.New("no checkout above this folder")
		}
		dir = filepath.Dir(dir)
	}
	return "", err
}

// Programs builds the test worker and the broken worker for arm64 and x86_64 into a new folder, as
// DIR/ARCH/hao-test-worker and DIR/ARCH/hao-broken-worker. The caller removes DIR.
func Programs() (dir string, err error) {
	top, err := Top()
	if err != nil {
		return "", err
	}
	python, err := exec.LookPath("python3.14")
	if err != nil {
		return "", err
	}
	if dir, err = os.MkdirTemp("", "hao-test-worker-"); err != nil {
		return "", err
	}
	if out, err := exec.Command(python, "-I", "-B", filepath.Join(top, "src", "build"), "test-worker", "--into", dir).CombinedOutput(); err != nil {
		os.RemoveAll(dir)
		return "", fmt.Errorf("src/build test-worker: %v\n%s", err, out)
	}
	return dir, nil
}

// Archs are the processors whose programs run on this Mac: its own, and x86_64 on Apple silicon with Rosetta.
func Archs() []string {
	if runtime.GOARCH == "arm64" {
		if exec.Command("/usr/bin/arch", "-x86_64", "/usr/bin/true").Run() == nil {
			return []string{"arm64", "x86_64"}
		}
		return []string{"arm64"}
	}
	return []string{"x86_64"}
}

// SHA256 is the checksum of the file PATH; it panics when the file cannot be read.
func SHA256(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		panic(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Ran is a step as its events told it.
type Ran struct {
	Board  work.Board
	Log    []string
	Events []work.Event // every event, also the progress a slow reader would not see
}

func (r *Ran) Event(e work.Event) {
	r.Events = append(r.Events, e)
	if l, ok := e.(work.Line); ok {
		r.Log = append(r.Log, l.Text)
	}
}

func (r *Ran) Close() error { return nil }

// Step runs FN as the one step of a job and returns what it was and how it ended.
func Step(ctx context.Context, fn func(context.Context, *work.Report) error) (*Ran, error) {
	plan := work.Plan{Layers: []work.Layer{{ID: "l"}}, Steps: []work.Step{{ID: "s", Layer: "l", Name: "S", Weight: 1}}}
	ran := &Ran{}
	var err error
	j := work.Begin(ctx, plan, func(r *work.Run) error {
		r.Keep(ran)
		err = r.Step("s", fn)
		return err
	})
	for batch := range j.Events() {
		for _, e := range batch {
			ran.Board.Apply(e)
		}
	}
	_ = j.Wait()
	return ran, err
}
