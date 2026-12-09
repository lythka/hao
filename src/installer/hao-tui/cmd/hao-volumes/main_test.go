package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestUsage(t *testing.T) {
	if run(nil) != 2 || run([]string{"list"}) != 2 || run([]string{"compare", "a"}) != 2 || run([]string{"erase", "x"}) != 2 {
		t.Fatal("a wrong command line is not exit 2")
	}
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.jsonl"), filepath.Join(dir, "b.jsonl")
	row := `{"path":"usr/bin/login","type":"file","mode":"4555","uid":0,"gid":0,"flags":"0","size":1,"sha256":"aa","links":1,"mtime":"1.0","birth":"1.0"}` + "\n"
	if err := os.WriteFile(a, []byte(row), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b, []byte(row), 0o644); err != nil {
		t.Fatal(err)
	}
	if run([]string{"compare", a, b}) != 0 {
		t.Fatal("two equal lists differ")
	}
	lost := `{"path":"usr/bin/login","type":"file","mode":"0555","uid":0,"gid":0,"flags":"0","size":1,"sha256":"aa","links":1,"mtime":"2.0","birth":"1.0"}` + "\n"
	if err := os.WriteFile(b, []byte(lost), 0o644); err != nil {
		t.Fatal(err)
	}
	if run([]string{"compare", a, b}) != 1 {
		t.Fatal("a lost set-ID bit is no difference")
	}
	if run([]string{"compare", "-skip", "usr/bin", a, b}) != 0 {
		t.Fatal("-skip does not leave the path out")
	}
}

// The System has hidden names at its top: .file, .vol.
func TestHiddenNamesAtTheTop(t *testing.T) {
	dir := t.TempDir()
	if err := errors.Join(os.WriteFile(filepath.Join(dir, ".file"), nil, 0o644), os.Mkdir(filepath.Join(dir, ".vol"), 0o755)); err != nil {
		t.Fatal(err)
	}
	if run([]string{"list", dir}) != 0 {
		t.Fatal("a volume with hidden names at its top cannot be listed")
	}
}
