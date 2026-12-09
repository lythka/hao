package install

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/assemble"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/bundle"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/detect"
)

// A server's image: listed first (no image bytes), then ssdinstall's handshake and stream; its question before the erase
// is answered only after the IMAGE and FINISH.json it saved are checked here. The fake ssdinstall copies a prepared
// IMAGE and FINISH.json into --meta-out, shows a code, asks, and writes ANSWERED with what it was told.
func TestInstallFromServer(t *testing.T) {
	top := repoTop(t)
	res, err := Resolve(t.Context(), &fakeHost{}, ResolveOptions{Top: top, Model: "MacBookPro9,2", Assembly: "mbp92-26B131", Command: "install"})
	if err != nil {
		t.Fatal(err)
	}
	fin, err := BuildFinishManifest(top, res, BuildInstallRecord(top, "", "", "", res, time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)), nil)
	if err != nil {
		t.Fatal(err)
	}
	prepared := func(model string) string {
		f := *fin
		f.Model = model
		finBytes, _ := EncodeFinish(&f)
		sum := sha256.Sum256(finBytes)
		d := t.TempDir()
		img := "format=" + bundle.Format + "\nname=test-img\nmodel=" + model + "\nsize=1000000000\nmin_target_size=1000000000\n" +
			"chunk_size=1048576\nsha256.FINISH.json=" + hex.EncodeToString(sum[:]) + "\n"
		_ = os.WriteFile(filepath.Join(d, "IMAGE"), []byte(img), 0o644)
		_ = os.WriteFile(filepath.Join(d, "FINISH.json"), finBytes, 0o644)
		return d
	}
	list := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/images" || r.URL.Query().Get("model") != "MacBookPro9,2" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, "id=test-img\tname=Test image\tmodel=MacBookPro9,2\tsize=1000000000\tdigest=00\n")
	}))
	defer list.Close()
	fake := func(src string) (tool, answered string) {
		dir := t.TempDir()
		tool, answered = filepath.Join(dir, "ssdinstall"), filepath.Join(dir, "answered")
		script := fmt.Sprintf(`#!/bin/sh
[ "$1" = install ] && [ "$3" = /dev/disk0 ] && [ "$4" = --meta-out ] || { echo "ERROR arguments $*"; exit 2; }
cp %q/IMAGE %q/FINISH.json "$5/"
echo "CODE 123 456"
echo "ASK erase disk0"
read name
echo "$name" > %q
[ "$name" = disk0 ] || { echo "ERROR aborted"; exit 1; }
echo "STEP write"
echo "PROGRESS write 1000000000 1000000000"
echo "DONE seconds=1"
`, src, src, answered)
		_ = os.WriteFile(tool, []byte(script), 0o755)
		return tool, answered
	}
	host := diskHost(t, struct {
		internal   bool
		virtual    bool
		size       int64
		rootDev    string
		dfDev      string
		devicePath string
		csr        string
		bootArgs   string
	}{internal: true})
	runner := &fakeRunner{handler: func(c assemble.Call) ([]byte, error) { return nil, nil }}
	var lines []string
	opts := func(tool string) Options {
		return Options{Top: top, Disk: "/dev/disk0", Confirm: "ERASE", SSDInstall: tool, NoRestart: true, Host: host, Runner: runner,
			EUID: func() int { return 0 }, OnLog: func(_ work.Level, s string) { lines = append(lines, s) }}
	}
	url := list.URL + "/v1/images/test-img"
	mac := &detect.Profile{Model: "MacBookPro9,2"}

	tool, answered := fake(prepared("MacBookPro9,2"))
	if err := InstallFromServer(t.Context(), opts(tool), url, mac, nil); err != nil {
		t.Fatalf("install: %v\n%s", err, strings.Join(lines, "\n"))
	}
	if got, _ := os.ReadFile(answered); strings.TrimSpace(string(got)) != "disk0" {
		t.Fatalf("answered %q", got)
	}
	if !strings.Contains(strings.Join(lines, "\n"), "The code is 123 456.") {
		t.Fatalf("the code was not shown:\n%s", strings.Join(lines, "\n"))
	}

	// the image the code was computed from is for another Mac: refused at the question, nothing written
	tool, answered = fake(prepared("MacBookPro11,1"))
	err = InstallFromServer(t.Context(), opts(tool), url, mac, nil)
	if CodeOf(err) != ExitRefused {
		t.Fatalf("another Mac's image: want exit %d, got %v", ExitRefused, err)
	}
	if got, _ := os.ReadFile(answered); strings.TrimSpace(string(got)) != "no" {
		t.Fatalf("answered %q to an image for another Mac", got)
	}

	// an image the server does not offer: stopped before ssdinstall runs
	if err := InstallFromServer(t.Context(), opts("/nonexistent"), list.URL+"/v1/images/other", mac, nil); err == nil ||
		!strings.Contains(err.Error(), "could not be found on the server") {
		t.Fatalf("an image not offered: %v", err)
	}
	if !IsServerImage(url) || IsServerImage("/Volumes/HAO/image") {
		t.Fatal("IsServerImage")
	}
}
