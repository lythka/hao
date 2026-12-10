package report

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeHost struct {
	answers map[string]string
}

func (f fakeHost) Run(_ context.Context, argv ...string) ([]byte, error) {
	key := strings.Join(argv, " ")
	if v, ok := f.answers[key]; ok {
		return []byte(v), nil
	}
	return nil, errors.New("no fake answer for " + key)
}

func TestScrubAndRedactJSON(t *testing.T) {
	raw := map[string]any{
		"command":   "install",
		"api_key":   "super-secret-value",
		"argv":      []any{"--token", "tok123", "--password=my secret pass", "--kit", "/Volumes/HAO/kit"},
		"nested":    map[string]any{"authHeader": "xyz", "ok": "keep"},
		"normalKey": "safe",
	}
	red := RedactJSON(raw).(map[string]any)
	if red["api_key"] != "[removed]" {
		t.Fatalf("api_key not redacted: %v", red["api_key"])
	}
	argv := red["argv"].([]any)
	if argv[1] != "[removed]" || argv[2] != "--password=[removed]" || argv[4] != "/Volumes/HAO/kit" {
		t.Fatalf("argv redaction mismatch: %v", argv)
	}
	if red["nested"].(map[string]any)["authHeader"] != "[removed]" || red["nested"].(map[string]any)["ok"] != "keep" {
		t.Fatalf("nested redaction mismatch: %v", red["nested"])
	}

	usersDir := "/" + "Users"
	sample := strings.Join([]string{
		"home " + usersDir + "/alice/docs and " + usersDir + "/Shared/data",
		"IOPlatformSerialNumber = C02SECRET123",
		"Hardware UUID: 11111111-2222-3333-4444-555555555555",
		"SSID: MyHomeWiFi",
		"url https://alice:hunter2@example.com/a?tok=abc#frag",
		`{"password": "pw", "ok": "yes"}`,
		"Authorization: Bearer abc.def.ghi",
		"token=secret99",
		"mail alice@example.org",
		"mac aa:bb:cc:dd:ee:ff",
		"ips 192.168.1.42 127.0.0.1 0.0.0.0 2001:db8::1 ::1 foo::bar",
		"vols /Volumes/HAO/kit /Volumes/HAOBOOT/x /Volumes/AliceSSD/foo",
		"vols2 Mounted /Volumes/HAO on /Volumes/Macintosh HD/foo, /Volumes/HAO-old/x",
		"host AliceMacBook and Alice Smith",
	}, "\n")
	priv := map[string]string{
		"AliceMacBook": "[computer name]",
		"Alice Smith":  "[name]",
		"alice":        "USER",
	}
	got := Scrub(sample, priv)
	for _, mustNot := range []string{
		"alice", "C02SECRET123", "11111111-2222-3333-4444-555555555555", "MyHomeWiFi",
		"hunter2", "tok=abc", "#frag", `"pw"`, "abc.def.ghi", "secret99",
		"example.org", "aa:bb:cc:dd:ee:ff", "192.168.1.42", "2001:db8::1", "AliceSSD", "Macintosh HD", "HAO-old",
		"AliceMacBook", "Alice Smith",
	} {
		if strings.Contains(got, mustNot) {
			t.Errorf("secret %q leaked in:\n%s", mustNot, got)
		}
	}
	for _, mustKeep := range []string{
		usersDir + "/USER/docs", usersDir + "/Shared/data",
		"127.0.0.1", "0.0.0.0", "::1", "foo::bar",
		"/Volumes/HAO/kit", "/Volumes/HAOBOOT/x", "/Volumes/[volume]/foo",
		"Mounted /Volumes/HAO on /Volumes/[volume]/foo, /Volumes/[volume]/x",
		"[computer name]", "[name]",
	} {
		if !strings.Contains(got, mustKeep) {
			t.Errorf("expected %q in:\n%s", mustKeep, got)
		}
	}
}

func TestCollectAndSafeWrite(t *testing.T) {
	dir := t.TempDir()
	logs := filepath.Join(dir, "logs")
	state := filepath.Join(dir, "state")
	if err := os.MkdirAll(logs, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(state, "patches/hao-20261209-100000"), 0o755); err != nil {
		t.Fatal(err)
	}
	usersDir := "/" + "Users"
	logJSON, _ := json.Marshal(map[string]any{"command": "install", "token": "leaked", "path": usersDir + "/bob/x"})
	if err := os.WriteFile(filepath.Join(logs, "install-20261209-120000.json"), logJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "install-record.json"), []byte(`{"disk":"disk0","model":"MacBookPro9,2"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "patches/hao-20261209-100000/record.json"),
		[]byte(`{"id":"hao-20261209-100000","state":"applied","packs":["core"],"snapshot":"snap1"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	instLog := filepath.Join(dir, "hao-installer.log")
	if err := os.WriteFile(instLog, []byte("line1\nserial number: C02LEAK999\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	host := fakeHost{answers: map[string]string{
		"sw_vers":                          "ProductName:\tmacOS\nProductVersion:\t26.7.3",
		"sysctl -n hw.model":               "MacBookPro9,2",
		"sysctl -n machdep.cpu.brand_string": "Intel Core i5",
		"sysctl -n hw.memsize":             "17179869184",
		"uname -m":                         "x86_64",
		"uname -v":                         "Darwin Kernel 25.0.0",
		"nvram boot-args":                  "boot-args\tamfi=0x80",
		"nvram csr-active-config":          "csr-active-config\t%03%08%00%00",
		"scutil --get ComputerName":        "BobMacBook",
		"id -F bob":                        "Bob Builder",
	}}
	text := Collect(t.Context(), Options{
		Host:          host,
		Env:           map[string]string{"USER": "bob", "HOME": usersDir + "/bob"},
		Folders:       []string{logs},
		State:         state,
		InstallerLogs: []string{instLog},
		Now:           func() time.Time { return time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC) },
		EUID:          func() int { return 0 },
	})
	for _, want := range []string{
		"hao report  2026-12-09 12:00:00",
		"== This Mac",
		"SIP (csr)      0x803",
		"memory         16 GB",
		"running as     root",
		"== Last command (install-20261209-120000.json)",
		`"token": "[removed]"`,
		usersDir + "/USER/x",
		"== Installer log (hao-installer.log)",
		"== Install record",
		"== Live patches",
		"hao-20261209-100000 applied packs core snapshot snap1",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	for _, leaked := range []string{"leaked", "C02LEAK999", "BobMacBook", "Bob Builder"} {
		if strings.Contains(text, leaked) {
			t.Errorf("leaked %q in:\n%s", leaked, text)
		}
	}

	// Safe write refuses existing file and symlinks when numbered=false
	out := filepath.Join(dir, "rep.txt")
	wrote, err := Write(out, text, false)
	if err != nil || wrote != out {
		t.Fatalf("Write failed: %s %v", wrote, err)
	}
	if _, err := Write(out, text, false); !errors.Is(err, os.ErrExist) {
		t.Fatalf("expected ErrExist, got %v", err)
	}
	// numbered=true picks rep-1.txt
	wrote2, err := Write(out, text, true)
	if err != nil || wrote2 != filepath.Join(dir, "rep-1.txt") {
		t.Fatalf("numbered Write got %s %v", wrote2, err)
	}
	// Symlink target is refused
	sym := filepath.Join(dir, "sym.txt")
	if err := os.Symlink(filepath.Join(dir, "target.txt"), sym); err != nil {
		t.Fatal(err)
	}
	if _, err := Write(sym, text, false); err == nil {
		t.Fatal("Write through symlink should fail")
	}
}
