package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeCIHost struct {
	answers map[string]struct {
		out string
		err error
	}
}

func (f fakeCIHost) Run(_ context.Context, args ...string) ([]byte, error) {
	key := strings.Join(args, " ")
	if a, ok := f.answers[key]; ok {
		return []byte(a.out), a.err
	}
	return nil, errors.New("unexpected command: " + key)
}

func TestCIDoctorReady(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "good.py"), []byte("#!/usr/bin/env python3.14\n"), 0o644)
	h := fakeCIHost{answers: map[string]struct {
		out string
		err error
	}{
		"/usr/local/bin/python3.14 --version":  {out: "Python 3.14.2\n"},
		"/usr/bin/git -C " + dir + " ls-files": {out: "good.py\n"},
		"go version":                           {out: "go version go1.27.4 darwin/arm64\n"},
		"/usr/bin/xcodebuild -version":         {out: "Xcode 27.2\nBuild version 27B52\n"},
		"/usr/bin/xcrun --no-cache --find metal": {out: "/usr/bin/metal\n"},
		"sw_vers -productVersion":              {out: "27.2.1\n"},
	}}
	checks := ciDoctor(context.Background(), h, dir, "ci", func(name string) (string, error) {
		return "/usr/local/bin/" + name, nil
	})
	for _, c := range checks {
		if c.State != OK {
			t.Fatalf("expected OK for %s, got %v (%s)", c.Name, c.State, c.Detail)
		}
	}
}

func TestCIDoctorFailuresAndWarnings(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "old.py"), []byte("#!/usr/bin/env python3\n"), 0o644)
	h := fakeCIHost{answers: map[string]struct {
		out string
		err error
	}{
		"/usr/bin/git -C " + dir + " ls-files": {out: "old.py\n"},
		"go version":                           {out: "go version go1.25.0 darwin/arm64\n"},
		"/usr/bin/xcodebuild -version":         {err: errors.New("no xcode")},
		"sw_vers -productVersion":              {out: "25.0\n"},
	}}
	checks := ciDoctor(context.Background(), h, dir, "ci", func(string) (string, error) {
		return "", errors.New("not found")
	})
	byName := map[string]Check{}
	for _, c := range checks {
		byName[c.Name] = c
	}
	if byName["python"].State != Fail {
		t.Fatalf("expected python Fail, got %+v", byName["python"])
	}
	if byName["go"].State != Fail {
		t.Fatalf("expected go Fail for 1.25.0 < 1.26.0, got %+v", byName["go"])
	}
	if byName["shebangs"].State != Warn {
		t.Fatalf("expected shebangs Warn, got %+v", byName["shebangs"])
	}
	if byName["xcode"].State != Warn {
		t.Fatalf("expected xcode Warn in ci mode, got %+v", byName["xcode"])
	}
	if byName["macos"].State != Warn {
		t.Fatalf("expected macos Warn for 25.0 < 26.0, got %+v", byName["macos"])
	}
}
