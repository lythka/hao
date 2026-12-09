package netboot

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash/crc32"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/bundle"
)

// The cases of src/installer/netboot/tests/test_pull.py, against this server: the protocol over loopback, and, with the
// pinned ssdinstall and ssdpush-agent (rows ssdinstall and ssdpush_agent_x86_64, x86_64: Rosetta on Apple silicon), the
// installs into --file targets. Without those rows the install tests skip.

const model = "TestModel1,1"

// gptImage writes a raw image of SIZE bytes: protective MBR, both GPTs, two partitions of random data from SEED.
func gptImage(t *testing.T, path string, size int64, seed uint64) {
	t.Helper()
	const sector = 512
	sectors := uint64(size / sector)
	rnd := rand.New(rand.NewPCG(seed, seed))
	img := make([]byte, size)
	img[446+4] = 0xEE
	binary.LittleEndian.PutUint32(img[446+12:], uint32(sectors-1))
	img[510], img[511] = 0x55, 0xAA
	entries := make([]byte, 128*128)
	parts := [][2]uint64{{2048, 4 << 20}, {12288, 6 << 20}}
	for k, p := range parts {
		e := entries[k*128:]
		copy(e, []byte{0x28, 0x73, 0x2a, 0xc1, 0x1f, 0xf8, 0xd2, 0x11, 0xba, 0x4b, 0x00, 0xa0, 0xc9, 0x3e, 0xc9, 0x3b})
		e[16] = byte(k + 1)
		binary.LittleEndian.PutUint64(e[32:], p[0])
		binary.LittleEndian.PutUint64(e[40:], p[0]+p[1]/sector-1)
		for i := p[0] * sector; i < p[0]*sector+p[1]; i += 8 {
			binary.LittleEndian.PutUint64(img[i:], rnd.Uint64())
		}
	}
	header := func(my, alt, elba uint64) []byte {
		h := make([]byte, 92)
		copy(h, "EFI PART")
		binary.LittleEndian.PutUint32(h[8:], 0x10000)
		binary.LittleEndian.PutUint32(h[12:], 92)
		binary.LittleEndian.PutUint64(h[24:], my)
		binary.LittleEndian.PutUint64(h[32:], alt)
		binary.LittleEndian.PutUint64(h[40:], 34)
		binary.LittleEndian.PutUint64(h[48:], sectors-34)
		h[56] = byte(seed)
		binary.LittleEndian.PutUint64(h[72:], elba)
		binary.LittleEndian.PutUint32(h[80:], 128)
		binary.LittleEndian.PutUint32(h[84:], 128)
		binary.LittleEndian.PutUint32(h[88:], crc32.ChecksumIEEE(entries))
		binary.LittleEndian.PutUint32(h[16:], crc32.ChecksumIEEE(h))
		return h
	}
	copy(img[sector:], header(1, sectors-1, 2))
	copy(img[2*sector:], entries)
	copy(img[(sectors-33)*sector:], entries)
	copy(img[(sectors-1)*sector:], header(sectors-1, 1, sectors-33))
	if err := os.WriteFile(path, img, 0o644); err != nil {
		t.Fatal(err)
	}
}

// makeBundle is a bundle folder OUT of a 16 MiB image (the last chunk partial), for MODEL, with FINISH when given.
func makeBundle(t *testing.T, out string, seed uint64, finish []byte) string {
	t.Helper()
	img := filepath.Join(t.TempDir(), "disk.img")
	gptImage(t, img, (16<<20)+(32<<10), seed)
	if err := bundle.Write(t.Context(), nil, img, out, bundle.Options{Name: "Test image", Model: model, MacOSBuild: "25X1",
		ChunkSize: 64 << 10, SegmentSize: 1 << 20, Finish: finish}); err != nil {
		t.Fatal(err)
	}
	return out
}

// served is a Server on loopback, free ports, offering BUNDLES; its user answers each request from answers.
type served struct {
	*Server
	url     string
	codes   chan string
	answers chan bool
	lines   []string
	mu      sync.Mutex
}

func serve(t *testing.T, once bool, bundles ...string) *served {
	t.Helper()
	s := &served{codes: make(chan string, 8), answers: make(chan bool, 8)}
	s.Server = &Server{Bundles: bundles, Bind: "127.0.0.1", Name: "test", Once: once, HTTPPort: freePort(t),
		Confirm: func(ctx context.Context, r Request) (bool, error) {
			s.codes <- r.Code
			select {
			case yes := <-s.answers:
				return yes, nil
			case <-ctx.Done():
				return false, ctx.Err()
			}
		},
		Log: func(text string) { s.mu.Lock(); s.lines = append(s.lines, text); s.mu.Unlock() }}
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- s.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-ended })
	for range 200 {
		if s.Addr() != "" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	s.url = "http://" + s.Addr() + "/"
	return s
}

// freePort is a TCP port of loopback nobody listens on now.
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func (s *served) log() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.lines, "\n")
}

func post(t *testing.T, url, body string) (int, map[string]string) {
	t.Helper()
	r, err := http.Post(url, "text/plain", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return r.StatusCode, readKV(b)
}

func status(t *testing.T, url string) int {
	t.Helper()
	r, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	return r.StatusCode
}

func TestCodeIsTheReadmes(t *testing.T) {
	// the Python server's sas() for these inputs (netboot-server.py, tests/test_netboot_server.py test_code)
	d, _ := hex.DecodeString(strings.Repeat("ab", 32))
	got := Code(d, bytes.Repeat([]byte{0x11}, 32), bytes.Repeat([]byte{0x22}, 32))
	h := sha256.Sum256(append(append(append([]byte("hao-netboot code v1\x00"), d...), bytes.Repeat([]byte{0x11}, 32)...), bytes.Repeat([]byte{0x22}, 32)...))
	n := binary.BigEndian.Uint64(h[:8]) % 1_000_000
	if want := fmt.Sprintf("%03d %03d", n/1000, n%1000); got != want || len(got) != 7 {
		t.Fatalf("code %q, want %q", got, want)
	}
}

func TestListAndRequestForAnotherModel(t *testing.T) {
	s := serve(t, false, makeBundle(t, filepath.Join(t.TempDir(), "test-image"), 1, nil))
	r, err := http.Get(s.url + "v1/images?model=" + model)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r.Body)
	r.Body.Close()
	line := strings.Split(strings.TrimSpace(string(b)), "\t")
	if line[0] != "id=test-image" || !strings.Contains(string(b), "name=Test image") || !strings.Contains(string(b), "model="+model) ||
		!strings.HasPrefix(line[len(line)-1], "digest=") {
		t.Fatalf("list: %q", b)
	}
	r, _ = http.Get(s.url + "v1/images?model=Other1,1")
	b, _ = io.ReadAll(r.Body)
	r.Body.Close()
	if len(b) != 0 {
		t.Fatalf("listed for another model: %q", b)
	}
	if code, _ := post(t, s.url+"v1/request", "model=Other1,1\nimage=test-image\n"); code != http.StatusConflict {
		t.Fatalf("a request for another model: %d", code)
	}
	if st := status(t, s.url+"files/x"); st != http.StatusNotFound {
		t.Fatalf("/files/: %d", st)
	}
}

func TestNoImageBytesBeforeConfirmation(t *testing.T) {
	s := serve(t, false, makeBundle(t, filepath.Join(t.TempDir(), "test-image"), 1, nil))
	code, a := post(t, s.url+"v1/request", "model="+model+"\nimage=test-image\n")
	if code != 200 || len(a["commit"]) != 64 {
		t.Fatalf("request: %d %v", code, a)
	}
	for _, name := range []string{"IMAGE", "index.bin", "head.bin", "stream.000"} {
		if st := status(t, s.url+"v1/session/"+a["session"]+"/"+name); st != http.StatusForbidden {
			t.Fatalf("%s before the handshake: %d", name, st)
		}
	}
	nt := bytes.Repeat([]byte{0x11}, 32)
	code, b := post(t, s.url+"v1/nonce", "session="+a["session"]+"\nnonce="+hex.EncodeToString(nt)+"\n")
	ns, _ := hex.DecodeString(b["reveal"])
	if code != 200 || Commitment(ns) != a["commit"] {
		t.Fatalf("the revealed number is not the committed one: %d %v", code, b)
	}
	d, _ := hex.DecodeString(a["digest"])
	if got := <-s.codes; got != Code(d, nt, ns) {
		t.Fatalf("this Mac shows %q, the target computes %q", got, Code(d, nt, ns))
	}
	// still waiting; the number is taken once
	if st := status(t, s.url+"v1/session/"+a["session"]+"/index.bin"); st != http.StatusForbidden {
		t.Fatalf("index.bin while waiting: %d", st)
	}
	if code, _ := post(t, s.url+"v1/nonce", "session="+a["session"]+"\nnonce="+strings.Repeat("22", 32)+"\n"); code != http.StatusConflict {
		t.Fatalf("a second number: %d", code)
	}
	s.answers <- true
	r, _ := http.Get(s.url + "v1/session/" + a["session"] + "?wait=20")
	st, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if strings.TrimSpace(string(st)) != "state=confirmed" {
		t.Fatalf("state after yes: %q", st)
	}
	// confirmed: the files, and ranges of them
	req, _ := http.NewRequest(http.MethodGet, s.url+"v1/session/"+a["session"]+"/IMAGE", nil)
	req.Header.Set("Range", "bytes=0-9")
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	part, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if r.StatusCode != http.StatusPartialContent || string(part) != "format=ssd" {
		t.Fatalf("a range of IMAGE: %d %q", r.StatusCode, part)
	}
	if s.Sent() != 10 {
		t.Fatalf("sent %d bytes", s.Sent())
	}
}

func TestSearch(t *testing.T) {
	s := serve(t, false, makeBundle(t, filepath.Join(t.TempDir(), "test-image"), 1, nil))
	ask := func(m string) string {
		c, err := net.Dial("udp4", s.SearchAddr())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		_, _ = c.Write([]byte(find + " " + m + " 0123456789abcdef"))
		_ = c.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		buf := make([]byte, 512)
		n, _ := c.Read(buf)
		return string(buf[:n])
	}
	if got, want := ask(model), here+" 0123456789abcdef "+s.url+" test"; got != want {
		t.Fatalf("search answer %q, want %q", got, want)
	}
	if got := ask("Other1,1"); got != "" {
		t.Fatalf("answered for another model: %q", got)
	}
}

// --- installs through the real ssdinstall and agent

// tools are the pinned ssdinstall and ssdpush-agent, from the checkout's rows.
func tools(t *testing.T) (ssdinstall, agent string) {
	t.Helper()
	top, _ := filepath.Abs("../../../../..")
	row := func(name string) string {
		b, err := os.ReadFile(filepath.Join(top, "pipeline/inputs/common", name))
		if err != nil {
			return ""
		}
		for line := range strings.Lines(string(b)) {
			if f := strings.Fields(line); len(f) == 2 && !strings.HasPrefix(f[0], "#") {
				return filepath.Join(top, f[1])
			}
		}
		return ""
	}
	ssdinstall, agent = row("ssdinstall"), row("ssdpush_agent_x86_64")
	for _, p := range []string{ssdinstall, agent} {
		if st, err := os.Stat(p); err != nil || st.Mode()&0o111 == 0 {
			t.Skipf("the pinned ssdinstall and ssdpush-agent are not in this checkout's store (%s)", p)
		}
	}
	if exec.Command("arch", "-x86_64", "/usr/bin/true").Run() != nil {
		t.Skip("x86_64 programs do not run here")
	}
	return ssdinstall, agent
}

func blank(t *testing.T, path string) string {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Truncate(20 << 20)
	f.Close()
	return path
}

// install runs ssdinstall install URL TARGET --file --yes; at its CODE line this Mac's user answers YES (after BEFORE).
func install(t *testing.T, s *served, url, target string, yes bool, before func(), extra ...string) (int, string, string) {
	t.Helper()
	ssdinstall, agent := tools(t)
	cmd := exec.Command(ssdinstall, append([]string{"install", url, target, "--file", "--yes", "--agent", agent, "--model", model,
		"--confirm-timeout", "60"}, extra...)...)
	out, _ := cmd.StdoutPipe()
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	shown := ""
	sc := bufio.NewScanner(out)
	for sc.Scan() {
		line := sc.Text()
		text.WriteString(line + "\n")
		if code, ok := strings.CutPrefix(line, "CODE "); ok {
			if before != nil {
				before()
			}
			select {
			case shown = <-s.codes:
			case <-time.After(20 * time.Second):
				t.Fatal("this Mac was not asked")
			}
			if shown != strings.TrimSpace(code) && yes {
				t.Logf("codes differ: target %q, this Mac %q", code, shown)
			}
			s.answers <- yes
		}
	}
	err := cmd.Wait()
	rc := 0
	if err != nil {
		rc = 1
	}
	return rc, text.String(), shown
}

func sum(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func TestHTTPInstallEqualsFolderInstall(t *testing.T) {
	ssdinstall, agent := tools(t)
	b := makeBundle(t, filepath.Join(t.TempDir(), "test-image"), 1, nil)
	ref := blank(t, filepath.Join(t.TempDir(), "ref.img"))
	if out, err := exec.Command(ssdinstall, "install", b, ref, "--file", "--yes", "--agent", agent).CombinedOutput(); err != nil {
		t.Fatalf("from the folder: %v\n%s", err, out)
	}
	s := serve(t, true, b)
	target := blank(t, filepath.Join(t.TempDir(), "t.img"))
	rc, out, _ := install(t, s, s.url+"v1/images/test-image", target, true, nil)
	if rc != 0 || !strings.Contains(out, "INFO verify:") {
		t.Fatalf("from the server: %d\n%s", rc, out)
	}
	if sum(t, target) != sum(t, ref) {
		t.Fatal("the disk from the server differs from the disk from the folder")
	}
	time.Sleep(200 * time.Millisecond)
	if !strings.Contains(s.log(), "verified") || !strings.Contains(s.log(), "one verified install: stopping") {
		t.Fatalf("the server's log: %s", s.log())
	}
}

func TestRefusedOnTheBuildMac(t *testing.T) {
	s := serve(t, false, makeBundle(t, filepath.Join(t.TempDir(), "test-image"), 1, nil))
	target := blank(t, filepath.Join(t.TempDir(), "t.img"))
	rc, out, _ := install(t, s, s.url+"v1/images/test-image", target, false, nil)
	if rc == 0 || !strings.Contains(out, "ERROR the build Mac refused the request") {
		t.Fatalf("refused: %d\n%s", rc, out)
	}
	if b, _ := os.ReadFile(target); !bytes.Equal(b, make([]byte, 20<<20)) {
		t.Fatal("something was written")
	}
}

func TestBundleChangedAfterHandshakeRefused(t *testing.T) {
	dir := t.TempDir()
	b := makeBundle(t, filepath.Join(dir, "test-image"), 1, nil)
	other := makeBundle(t, filepath.Join(t.TempDir(), "other"), 2, nil)
	s := serve(t, false, b)
	target := blank(t, filepath.Join(t.TempDir(), "t.img"))
	swap := func() { // after the code, before this Mac's yes: another image in its place
		_ = os.RemoveAll(b)
		if err := os.Rename(other, b); err != nil {
			t.Fatal(err)
		}
	}
	rc, out, _ := install(t, s, s.url+"v1/images/test-image", target, true, swap)
	if rc == 0 || !strings.Contains(out, "is not the one the code") {
		t.Fatalf("changed bundle: %d\n%s", rc, out)
	}
}

// proxy relays to the server; it cuts the first DROP stream replies after AFTER bytes, and EDIT changes the small ones.
func proxy(t *testing.T, to string, drop, after int, edit func(head string, reply []byte) []byte) (string, *int) {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	dropped := new(int)
	var mu sync.Mutex
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				br := bufio.NewReader(c)
				req, err := http.ReadRequest(br)
				if err != nil {
					return
				}
				req.RequestURI, req.URL.Scheme, req.URL.Host = "", "http", to
				req.Header.Set("Connection", "close")
				r, err := http.DefaultTransport.RoundTrip(req)
				if err != nil {
					return
				}
				defer r.Body.Close()
				head := req.Method + " " + req.URL.Path
				stream := req.Method == http.MethodGet && strings.Contains(req.URL.Path, "/stream.")
				mu.Lock()
				cut := stream && *dropped < drop
				if cut {
					*dropped++
				}
				mu.Unlock()
				if !stream && edit != nil {
					b, _ := io.ReadAll(r.Body)
					b = edit(head, b)
					r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(b)), int64(len(b))
					r.Header.Set("Content-Length", fmt.Sprint(len(b)))
				}
				r.Close = true
				if cut {
					var buf bytes.Buffer
					_ = r.Write(&buf)
					_, _ = c.Write(buf.Bytes()[:min(after, buf.Len())])
					return
				}
				_ = r.Write(c)
			}()
		}
	}()
	return "http://" + ln.Addr().String() + "/", dropped
}

func TestDroppedConnectionsResume(t *testing.T) {
	b := makeBundle(t, filepath.Join(t.TempDir(), "test-image"), 1, nil)
	ssdinstall, agent := tools(t)
	ref := blank(t, filepath.Join(t.TempDir(), "ref.img"))
	if out, err := exec.Command(ssdinstall, "install", b, ref, "--file", "--yes", "--agent", agent).CombinedOutput(); err != nil {
		t.Fatalf("from the folder: %v\n%s", err, out)
	}
	s := serve(t, false, b)
	url, dropped := proxy(t, s.Addr(), 3, 300_000, nil)
	target := blank(t, filepath.Join(t.TempDir(), "t.img"))
	rc, out, _ := install(t, s, url+"v1/images/test-image", target, true, nil)
	if rc != 0 || *dropped != 3 || strings.Count(out, "INFO network: connection lost") != 3 {
		t.Fatalf("resume: rc %d, dropped %d\n%s", rc, *dropped, out)
	}
	if sum(t, target) != sum(t, ref) {
		t.Fatal("the resumed disk differs")
	}
}

func TestWrongCodeRefused(t *testing.T) {
	for _, field := range []string{"digest", "reveal"} {
		t.Run(field, func(t *testing.T) {
			s := serve(t, false, makeBundle(t, filepath.Join(t.TempDir(), "test-image"), 1, nil))
			url, _ := proxy(t, s.Addr(), 0, 0, func(_ string, b []byte) []byte {
				lines := strings.Split(string(b), "\n")
				for i, l := range lines {
					if v, ok := strings.CutPrefix(l, field+"="); ok && v != "" {
						c := "0"
						if v[0] == '0' {
							c = "1"
						}
						lines[i] = field + "=" + c + v[1:]
					}
				}
				return []byte(strings.Join(lines, "\n"))
			})
			target := blank(t, filepath.Join(t.TempDir(), "t.img"))
			var rc int
			var out string
			if field == "digest" { // the target shows another code; this Mac's user (wrongly) says yes
				rc, out, _ = install(t, s, url+"v1/images/test-image", target, true, nil)
				if !strings.Contains(out, "is not the one the code") {
					t.Fatalf("an edited digest:\n%s", out)
				}
			} else {
				ssdinstall, agent := tools(t)
				b, err := exec.Command(ssdinstall, "install", url+"v1/images/test-image", target, "--file", "--yes", "--agent", agent, "--model", model).CombinedOutput()
				rc, out = 0, string(b)
				if err != nil {
					rc = 1
				}
				if !strings.Contains(out, "does not match what it committed to") {
					t.Fatalf("an edited number:\n%s", out)
				}
			}
			if rc == 0 {
				t.Fatal("installed")
			}
			if b, _ := os.ReadFile(target); !bytes.Equal(b, make([]byte, 20<<20)) {
				t.Fatal("something was written")
			}
		})
	}
}

func TestFinishManifestComesWithTheImage(t *testing.T) {
	finish := []byte(`{"schema":1,"kind":"hao-finish"}` + "\n")
	s := serve(t, false, makeBundle(t, filepath.Join(t.TempDir(), "with-finish"), 7, finish))
	meta := t.TempDir()
	target := blank(t, filepath.Join(t.TempDir(), "t.img"))
	rc, out, _ := install(t, s, s.url+"v1/images/with-finish", target, true, nil, "--meta-out", meta)
	if rc != 0 {
		t.Fatalf("install: %s", out)
	}
	got, _ := os.ReadFile(filepath.Join(meta, "FINISH.json"))
	img, _ := os.ReadFile(filepath.Join(meta, "IMAGE"))
	if !bytes.Equal(got, finish) || !bytes.Contains(img, []byte("sha256.FINISH.json=")) {
		t.Fatalf("meta-out: FINISH %q, IMAGE %q", got, img)
	}
}
