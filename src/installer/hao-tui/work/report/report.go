// Package report collects and redacts diagnostic reports for GitHub issues (tools/hao/src/report.py) without Python.
package report

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/detect"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/trust"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/vol"
)

const (
	SystemLogs = "/Library/Logs/hao"
	StateDir   = "/private/var/db/hao"
	KeepLogs   = 30
	TailLines  = 300
	maxLogSize = 4 << 20
)

var (
	DefaultInstallerLogs = []string{
		"/private/var/log/hao-installer-session.log",
		"/private/var/log/hao-installer.log",
	}
	reLogName = regexp.MustCompile(`^[A-Za-z0-9._-]+-[0-9-]+\.json$`)
)

// Options configures Collect. Zero values use the live system defaults.
type Options struct {
	Top           string
	Host          engine.Host
	Env           map[string]string
	Folders       []string
	State         string
	InstallerLogs []string
	Now           func() time.Time
	EUID          func() int
	CSR           func(context.Context, engine.Host) (uint32, bool)
}

// EnvMap turns os.Environ() into a map.
func EnvMap(environ []string) map[string]string {
	m := make(map[string]string, len(environ))
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok {
			m[k] = v
		}
	}
	return m
}

// LogDirs returns every command-log folder to inspect, matching tools/hao/src/report.py log_dirs().
func LogDirs(env map[string]string) []string {
	if d := env["HAO_LOGS"]; d != "" {
		return []string{d}
	}
	var out []string
	add := func(p string) {
		if p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	if s := env["HAO_STICK"]; s != "" {
		add(filepath.Join(s, "logs"))
	}
	add(SystemLogs)
	home := env["HOME"]
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if home != "" {
		add(filepath.Join(home, "Library", "Logs", "hao"))
	}
	return out
}

// ReadCSR reports the active SIP CSR mask when readable via nvram/csrutil without cgo.
func ReadCSR(ctx context.Context, host engine.Host) (uint32, bool) {
	if host == nil {
		return 0, false
	}
	if raw, err := host.Run(ctx, "nvram", "csr-active-config"); err == nil {
		if _, val, ok := strings.Cut(strings.TrimSpace(string(raw)), "\t"); ok {
			if n, ok := decodeNVRAMUint32(val); ok {
				return n, true
			}
		}
	}
	if out, err := host.Run(ctx, "csrutil", "status"); err == nil {
		text := string(out)
		switch {
		case strings.Contains(text, "status: enabled."):
			return 0, true
		case strings.Contains(text, "status: disabled."):
			return 0x7f, true
		case strings.Contains(text, "Filesystem Protections: disabled"):
			return 0x2, true
		}
	}
	return 0, false
}

func decodeNVRAMUint32(s string) (uint32, bool) {
	var b []byte
	for i := 0; i < len(s); {
		if s[i] == '%' && i+2 < len(s) {
			v, err := strconv.ParseUint(s[i+1:i+3], 16, 8)
			if err != nil {
				return 0, false
			}
			b = append(b, byte(v))
			i += 3
		} else {
			b = append(b, s[i])
			i++
		}
	}
	if len(b) == 0 || len(b) > 4 {
		return 0, false
	}
	var out uint32
	for i, x := range b {
		out |= uint32(x) << (8 * i)
	}
	return out, true
}

// Collect gathers every diagnostic section and scrubs private details before returning the text.
func Collect(ctx context.Context, opts Options) string {
	host := opts.Host
	if host == nil {
		host = engine.System{}
	}
	env := opts.Env
	if env == nil {
		env = EnvMap(os.Environ())
	}
	folders := opts.Folders
	if folders == nil {
		folders = LogDirs(env)
	}
	state := opts.State
	if state == "" {
		state = StateDir
	}
	instLogs := opts.InstallerLogs
	if instLogs == nil {
		instLogs = DefaultInstallerLogs
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	euidFn := opts.EUID
	if euidFn == nil {
		euidFn = os.Geteuid
	}
	csrFn := opts.CSR
	if csrFn == nil {
		csrFn = ReadCSR
	}

	parts := []string{
		"hao report  " + nowFn().Format("2006-01-02 15:04:05"),
		"For a GitHub issue. Removed before writing: serial number, hardware UUID, computer name, user names, " +
			"Wi-Fi names, disk volume names, e-mail, IP and hardware addresses, credentials and query strings in URLs. " +
			"Read it before you share it: messages from programs can hold other details.",
	}
	section := func(title, body string) {
		body = strings.TrimRight(body, " \t\r\n")
		if body == "" {
			body = "(none)"
		}
		parts = append(parts, "", "== "+title, body)
	}

	// 1. hao version
	section("hao", formatVersion(ctx, host, opts.Top, env))

	// 2. This Mac
	csr, csrOK := csrFn(ctx, host)
	csrText := "unknown"
	if csrOK {
		csrText = fmt.Sprintf("0x%x", csr)
	}
	bootArgs := ""
	if raw := runOut(ctx, host, "nvram", "boot-args"); raw != "" {
		_, bootArgs, _ = strings.Cut(raw, "\t")
	}
	if bootArgs == "" {
		bootArgs = "(none)"
	}
	memText := "unknown"
	if memStr := runOut(ctx, host, "sysctl", "-n", "hw.memsize"); memStr != "" {
		if n, err := strconv.ParseInt(memStr, 10, 64); err == nil {
			memText = fmt.Sprintf("%d GB", n/(1<<30))
		}
	}
	runningAs := "a user"
	if euidFn() == 0 {
		runningAs = "root"
	}
	macLines := []string{
		runOut(ctx, host, "sw_vers"),
		fmt.Sprintf("model          %s", runOut(ctx, host, "sysctl", "-n", "hw.model")),
		fmt.Sprintf("cpu            %s", runOut(ctx, host, "sysctl", "-n", "machdep.cpu.brand_string")),
		fmt.Sprintf("memory         %s", memText),
		fmt.Sprintf("machine        %s", runOut(ctx, host, "uname", "-m")),
		fmt.Sprintf("kernel         %s", runOut(ctx, host, "uname", "-v")),
		fmt.Sprintf("SIP (csr)      %s", csrText),
		fmt.Sprintf("boot-args      %s", bootArgs),
		fmt.Sprintf("running as     %s", runningAs),
	}
	section("This Mac", strings.Join(macLines, "\n"))

	// 3. hao detect
	section("hao detect", collectDetect(ctx, host, opts.Top))

	// 4 & 5. Command logs
	cands := findLogs(folders)
	if len(cands) > 0 {
		newest := cands[0]
		section("Last command ("+filepath.Base(newest.path)+")", readRedactedJSON(newest.path))
		if len(cands) > 1 {
			n := min(len(cands)-1, KeepLogs)
			names := make([]string, n)
			for i := 0; i < n; i++ {
				names[i] = filepath.Base(cands[i+1].path)
			}
			section("Earlier command logs", strings.Join(names, "\n"))
		}
	} else {
		section("Last command", "no hao command log (looked in "+strings.Join(folders, ", ")+")")
	}

	// 6. Installer Recovery logs
	for _, p := range instLogs {
		if body, ok := readTail(p, TailLines); ok {
			section("Installer log ("+filepath.Base(p)+")", body)
		}
	}

	// 7. Install record
	recPath := filepath.Join(state, "install-record.json")
	if st, err := os.Lstat(recPath); err == nil && st.Mode().IsRegular() {
		section("Install record", readRedactedJSON(recPath))
	} else {
		section("Install record", "none ("+recPath+")")
	}

	// 8. Live patches
	if lines := readLivePatches(state); len(lines) > 0 {
		section("Live patches", strings.Join(lines, "\n"))
	}

	return Scrub(strings.Join(parts, "\n")+"\n", Secrets(ctx, host, env))
}

func formatVersion(ctx context.Context, host engine.Host, top string, env map[string]string) string {
	type kv struct{ k, v string }
	var rows []kv
	var relPath string
	if stick := env["HAO_STICK"]; stick != "" {
		if p := filepath.Join(stick, "release.json"); isPlainFile(p) {
			relPath = p
		}
	}
	if relPath == "" && top != "" {
		if p := filepath.Join(top, "tools", "hao", "release.json"); isPlainFile(p) {
			relPath = p
		}
	}
	if relPath != "" && top != "" {
		keys, kerr := trust.Load(top)
		if kerr == nil {
			signed, err := keys.Release(relPath)
			if err == nil {
				defer signed.Close()
				var meta struct {
					Release    string `json:"release"`
					Version    string `json:"version"`
					HaoPatcher string `json:"hao_patcher"`
				}
				if json.Unmarshal(signed.Data, &meta) == nil {
					if rel := firstNonEmpty(meta.Release, meta.Version); rel != "" {
						rows = append(rows, kv{"release", rel})
					}
					if signed.Unsigned != "" {
						rows = append(rows, kv{"release_signature", "NOT verified: " + signed.Unsigned})
					} else {
						rows = append(rows, kv{"release_signature", "verified (" + signed.Key.Fingerprint + ")"})
					}
					if meta.HaoPatcher != "" {
						rows = append(rows, kv{"release_commit", meta.HaoPatcher})
					}
				} else {
					rows = append(rows, kv{"release", "release.json unreadable"})
				}
			} else {
				rows = append(rows, kv{"release", "release.json beside hao is not verified: its claims are not shown"})
				rows = append(rows, kv{"release_signature", "NOT verified: " + err.Error()})
			}
		}
	}
	if top != "" {
		hasGit := false
		if _, err := os.Stat(filepath.Join(top, ".git")); err == nil {
			hasGit = true
		}
		if !hasGit {
			if b, err := os.ReadFile(filepath.Join(top, "tools", "hao", "VERSION")); err == nil {
				if c := strings.TrimSpace(string(b)); c != "" {
					rows = append(rows, kv{"commit", c})
				}
			}
		} else if c := runOut(ctx, host, "/usr/bin/git", "-c", "safe.directory="+top, "-C", top, "describe", "--always", "--dirty", "--abbrev=12"); c != "" {
			rows = append(rows, kv{"commit", c})
		}
	}
	if len(rows) == 0 {
		return "version unknown (no release.json and no git checkout)"
	}
	lines := make([]string, len(rows))
	for i, r := range rows {
		lines[i] = fmt.Sprintf("%-15s %s", r.k, r.v)
	}
	return strings.Join(lines, "\n")
}

func collectDetect(ctx context.Context, host engine.Host, top string) string {
	if top == "" {
		return "failed: hao folder not found"
	}
	tree, err := detect.Open(top)
	if err != nil {
		return "failed: " + err.Error()
	}
	facts, err := detect.Read(ctx, host)
	if err != nil {
		return "failed: " + err.Error()
	}
	prof, err := tree.Profile(facts)
	if err != nil {
		return "failed: " + err.Error()
	}
	return strings.TrimRight(string(prof.File()), "\n")
}

type logEntry struct {
	mtime time.Time
	path  string
}

func findLogs(folders []string) []logEntry {
	var found []logEntry
	for _, dir := range folders {
		root, err := os.OpenRoot(dir)
		if err != nil {
			continue
		}
		entries, err := fs.ReadDir(root.FS(), ".")
		if err == nil {
			for i, d := range entries {
				if i >= 10000 {
					break
				}
				name := d.Name()
				if !reLogName.MatchString(name) {
					continue
				}
				st, err := root.Lstat(name)
				if err != nil || !st.Mode().IsRegular() || st.Size() > maxLogSize {
					continue
				}
				found = append(found, logEntry{mtime: st.ModTime(), path: filepath.Join(dir, name)})
			}
		}
		root.Close()
	}
	slices.SortFunc(found, func(a, b logEntry) int {
		if !a.mtime.Equal(b.mtime) {
			if a.mtime.After(b.mtime) {
				return -1
			}
			return 1
		}
		return strings.Compare(b.path, a.path)
	})
	return found
}

func readRedactedJSON(path string) string {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return fmt.Sprintf("unreadable: %s is not a plain file in a plain folder of its owner, or is larger than 4 MB", path)
	}
	defer root.Close()
	f, err := vol.OpenPlain(root, filepath.Base(path))
	if err != nil {
		return fmt.Sprintf("unreadable: %s is not a plain file in a plain folder of its owner, or is larger than 4 MB", path)
	}
	defer f.Close()
	data, err := vol.ReadAll(f, maxLogSize)
	if err != nil {
		return fmt.Sprintf("unreadable: %s is not a plain file in a plain folder of its owner, or is larger than 4 MB", path)
	}
	var decoded any
	if err := json.Unmarshal(data, &decoded); err != nil {
		return "unreadable: " + err.Error()
	}
	out, err := json.MarshalIndent(RedactJSON(decoded), "", " ")
	if err != nil {
		return "unreadable: " + err.Error()
	}
	return string(out)
}

func readTail(path string, maxLines int) (string, bool) {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() {
		return "", false
	}
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return "unreadable: " + err.Error(), true
	}
	defer f.Close()
	data, err := vol.ReadAll(f, maxLogSize)
	if err != nil {
		return "unreadable: " + err.Error(), true
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(lines) > maxLines {
		prefix := fmt.Sprintf("(%d earlier lines left out)", len(lines)-maxLines)
		lines = append([]string{prefix}, lines[len(lines)-maxLines:]...)
	}
	return strings.Join(lines, "\n"), true
}

func readLivePatches(state string) []string {
	dir := filepath.Join(state, "patches")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var lines []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name(), "record.json"))
		if err != nil {
			continue
		}
		var rec struct {
			ID       string   `json:"id"`
			State    string   `json:"state"`
			Packs    []string `json:"packs"`
			Snapshot any      `json:"snapshot"`
		}
		if json.Unmarshal(b, &rec) != nil {
			continue
		}
		lines = append(lines, fmt.Sprintf("%s %s packs %s snapshot %v", rec.ID, rec.State, strings.Join(rec.Packs, ","), rec.Snapshot))
	}
	return lines
}

// DefaultOutput returns hao-report-DATE.txt in cwd if writable, else /private/tmp.
func DefaultOutput(now time.Time, cwd string) string {
	name := "hao-report-" + now.Format("20060102-150405") + ".txt"
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	if cwd != "" && unix.Access(cwd, unix.W_OK) == nil {
		return filepath.Join(cwd, name)
	}
	return filepath.Join("/private/tmp", name)
}

// Write creates a new 0600 file at PATH without following symlinks or overwriting existing files.
// When numbered is true, tries -1 .. -9 suffixes on EEXIST.
func Write(path, text string, numbered bool) (string, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	limit := 1
	if numbered {
		limit = 10
	}
	ext := filepath.Ext(path)
	stem := strings.TrimSuffix(path, ext)
	for n := 0; n < limit; n++ {
		cand := path
		if n > 0 {
			cand = fmt.Sprintf("%s-%d%s", stem, n, ext)
		}
		f, err := os.OpenFile(cand, os.O_WRONLY|os.O_CREATE|os.O_EXCL|unix.O_NOFOLLOW, 0o600)
		if err != nil {
			if errors.Is(err, os.ErrExist) {
				continue
			}
			return "", err
		}
		_, werr := f.WriteString(text)
		cerr := f.Close()
		if werr != nil || cerr != nil {
			_ = os.Remove(cand)
			return "", errors.Join(werr, cerr)
		}
		return cand, nil
	}
	return "", fmt.Errorf("%s exists already: %w", path, os.ErrExist)
}

func isPlainFile(p string) bool {
	st, err := os.Lstat(p)
	return err == nil && st.Mode().IsRegular()
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
