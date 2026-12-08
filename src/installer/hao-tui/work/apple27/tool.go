package apple27

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/sethvargo/go-retry"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// ToolVersion is the ipsw release the input row ipsw_tool pins.
const ToolVersion = "3.1.737"

// keyPrefix holds an encrypted image's first bytes: the address and the request for its key are there.
const keyPrefix = 4 << 20

// runner names the macOS programs the package runs; a test gives its own.
type runner struct{ aea, hdiutil string }

var system = runner{"/usr/bin/aea", "/usr/bin/hdiutil"}

// command is a program in its own process group, so a stopped job takes its children with it.
func command(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	return cmd
}

// tool is the ipsw program, unpacked from its checked archive into a private folder that is also its home.
type tool struct {
	dir, path string
	runs      runner
	pause     time.Duration
}

func openTool(ctx context.Context, c Config) (_ *tool, err error) {
	bad := func(err error) error {
		return &work.Stop{What: "the tool that opens Apple's images cannot be used", Left: "nothing was made",
			Do: []string{"Start again: hao downloads the tool again when it is not the right one."}, Err: err}
	}
	dir, err := os.MkdirTemp(c.Work, "ipsw-tool-") // 0700
	if err != nil {
		return nil, bad(err)
	}
	defer func() {
		if err != nil {
			os.RemoveAll(dir)
		}
	}()
	t := &tool{dir: dir, path: filepath.Join(dir, "ipsw"), runs: c.runs, pause: max(c.pause, 1)}
	b, err := os.ReadFile(c.Tool) // 58 MB: checked and unpacked from the same bytes
	if err != nil {
		return nil, bad(err)
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(b)); got != c.ToolPin.SHA256 {
		return nil, bad(fmt.Errorf("%s: sha256 %s, want %s", c.Tool, got, c.ToolPin.SHA256))
	}
	if err := untool(b, t.path); err != nil {
		return nil, bad(err)
	}
	out, err := t.command(ctx, "version").Output()
	if err == nil && !strings.Contains(string(out), "Version: "+ToolVersion+",") {
		err = fmt.Errorf("it is %q, want %s", strings.TrimSpace(string(out)), ToolVersion)
	}
	if err != nil {
		return nil, stopped(ctx, bad(fmt.Errorf("ipsw version: %w", err)))
	}
	return t, nil
}

// untool unpacks the program, the archive's member ipsw, to PATH.
func untool(archive []byte, path string) error {
	z, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return err
	}
	for r := tar.NewReader(z); ; {
		h, err := r.Next()
		if err != nil {
			return fmt.Errorf("the archive has no ipsw: %w", err)
		}
		if h.Name != "ipsw" || h.Typeflag != tar.TypeReg {
			continue
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o700)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, r)
		return errors.Join(err, f.Close())
	}
}

// command runs the tool with a home of its own: it reads no configuration of the user's and leaves nothing in their home.
// Of the environment it gets only the proxy settings.
func (t *tool) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := command(ctx, t.path, args...)
	cmd.Dir = t.dir
	cmd.Env = []string{"HOME=" + t.dir, "TMPDIR=" + t.dir, "PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
	for _, v := range os.Environ() {
		if name, _, _ := strings.Cut(v, "="); strings.HasSuffix(strings.ToLower(name), "_proxy") {
			cmd.Env = append(cmd.Env, v)
		}
	}
	return cmd
}

// key asks Apple for the key of the encrypted image F: the one small request this package makes to the internet.
func (t *tool) key(ctx context.Context, rep *work.Report, f *zip.File) (string, error) {
	r, err := f.Open()
	if err != nil {
		return "", failed("an encrypted image could not be read", err)
	}
	defer r.Close()
	head, err := os.CreateTemp(t.dir, "head-*.aea")
	if err != nil {
		return "", failed("an encrypted image could not be read", err)
	}
	defer os.Remove(head.Name())
	_, err = io.Copy(head, io.LimitReader(r, keyPrefix))
	if err := errors.Join(err, head.Close()); err != nil {
		return "", failed("an encrypted image could not be read", err)
	}
	var key string
	err = retry.Do(ctx, retry.WithMaxRetries(4, retry.NewExponential(t.pause)), func(ctx context.Context) error {
		ask, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		cmd := t.command(ask, "fw", "aea", "-k", head.Name())
		var stderr tail
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		key = strings.TrimSpace(lines[len(lines)-1])
		if err == nil && validKey(key) {
			return nil
		}
		rep.Log(work.Warn, "Apple's key server gave no key for "+f.Name+": "+stderr.String())
		return retry.RetryableError(fmt.Errorf("ipsw fw aea -k %s: %w: %s", f.Name, errors.Join(err, errNoKey), stderr.String()))
	})
	if err != nil {
		return "", stopped(ctx, &work.Stop{What: "Apple's key for a macOS 27 image could not be fetched", Why: "Apple's key server did not answer",
			Left: "nothing was written", Do: []string{"Check the internet connection and start again."}, Err: err})
	}
	return key, nil
}

var errNoKey = errors.New("no key")

func validKey(s string) bool {
	b, ok := strings.CutPrefix(s, "base64:")
	raw, err := base64.StdEncoding.DecodeString(b)
	return ok && err == nil && len(raw) > 0
}

// decrypt runs aea on FROM and gives its output to TAKE.
func (t *tool) decrypt(ctx context.Context, key string, from io.Reader, take func(io.Reader) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	cmd := command(ctx, t.runs.aea, "decrypt", "-key-value", key)
	cmd.Stdin = bufio.NewReaderSize(from, 1<<20)
	var stderr tail
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	if err := take(out); err != nil {
		cancel(err) // end aea: nobody reads it any more
		_ = cmd.Wait()
		return err
	}
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("aea: %w: %s", err, stderr.String())
	}
	return nil
}

// tail keeps the last of what a program says.
type tail struct{ b []byte }

func (t *tail) Write(b []byte) (int, error) {
	t.b = append(t.b, b...)
	t.b = t.b[max(0, len(t.b)-2000):]
	return len(b), nil
}

func (t *tail) String() string { return strings.TrimSpace(string(t.b)) }
