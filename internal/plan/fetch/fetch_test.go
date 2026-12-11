package fetch

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/plan/jobs"
)

var content = bytes.Repeat([]byte("0123456789abcdef"), 200_000) // 3.2 MB: more than one buffer

func digest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

func pinned(name string, b []byte, urls ...string) File {
	return File{Name: name, URLs: urls, Size: int64(len(b)), SHA256: digest(b)}
}

// server serves files by path, with ranges, and remembers what was asked. A path in odd has its own handler.
type server struct {
	*httptest.Server
	mu    sync.Mutex
	files map[string][]byte
	odd   map[string]http.HandlerFunc
	hits  []string
}

func serve(t *testing.T) *server {
	s := &server{files: map[string][]byte{"/file": content, "/wrong": []byte("not it")}, odd: map[string]http.HandlerFunc{}}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.hits = append(s.hits, strings.TrimSpace(r.Method+" "+r.URL.Path+" "+r.Header.Get("Range")))
		b, ok := s.files[r.URL.Path]
		odd := s.odd[r.URL.Path]
		s.mu.Unlock()
		switch {
		case odd != nil:
			odd(w, r)
		case ok:
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(b))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *server) asked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.hits
	s.hits = nil
	return h
}

// ended is how a run went: each step's state, the log and the error.
type ended struct {
	states map[string]work.State
	lines  []string
	err    error
}

// fetched runs All for S as a job.
func fetched(t *testing.T, s *Set, o Options) ended {
	t.Helper()
	return job(t, s, o, func(run *jobs.Run) error { return All(run, s, o) }, nil)
}

func job(t *testing.T, s *Set, o Options, fn func(*jobs.Run) error, seen func(*jobs.Job, work.Event)) ended {
	t.Helper()
	plan := work.Plan{Layers: []work.Layer{{ID: "l"}}}
	step := func(id work.StepID) { plan.Steps = append(plan.Steps, work.Step{ID: id, Layer: "l", Name: string(id)}) }
	for _, f := range s.Files {
		step(jobs.GetStep(f.Name))
	}
	if s.Archive != nil && o.Given == "" {
		step(jobs.GetStep(s.Archive.Name))
	}
	if s.Members != nil {
		step(jobs.StepPlace)
	}
	j := jobs.Begin(context.Background(), plan, fn)
	e := ended{states: map[string]work.State{}}
	for batch := range j.Events() {
		for _, ev := range batch {
			switch ev := ev.(type) {
			case work.End:
				e.states[strings.TrimPrefix(string(ev.Step), "get:")] = ev.State
			case work.Line:
				e.lines = append(e.lines, ev.Text)
			case work.Progress:
				if ev.Done > ev.Total && ev.Total > 0 {
					t.Errorf("%s: %d of %d bytes", ev.Step, ev.Done, ev.Total)
				}
			}
			if seen != nil {
				seen(j, ev)
			}
		}
	}
	e.err = j.Wait()
	return e
}

func options(t *testing.T) Options {
	return Options{Cache: filepath.Join(t.TempDir(), "cache"), stall: time.Minute, pause: time.Microsecond}
}

func one(f File) *Set { return &Set{Files: []File{f}} }

func stop(t *testing.T, err error, says string) *work.Stop {
	t.Helper()
	var s *work.Stop
	if !errors.As(err, &s) {
		t.Fatalf("not a Stop: %v", err)
	}
	if !strings.Contains(s.Error(), says) || s.Left == "" || len(s.Do) == 0 {
		t.Errorf("want %q in %+v", says, s)
	}
	return s
}

// left is every file in the cache, as folder/name.
func left(t *testing.T, o Options) []string {
	t.Helper()
	var out []string
	_ = filepath.WalkDir(o.Cache, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(o.Cache, p)
			out = append(out, rel)
		}
		return nil
	})
	return out
}

func holds(t *testing.T, o Options, b []byte) {
	t.Helper()
	got, err := os.ReadFile(Path(o.Cache, digest(b)))
	if err != nil || !bytes.Equal(got, b) {
		t.Errorf("the cache does not hold the file: %d bytes, %v", len(got), err)
	}
}

// begun leaves B as what an earlier run got of F.
func begun(t *testing.T, o Options, f File, b []byte) string {
	t.Helper()
	for _, d := range []string{"", "partial", "sha256"} {
		if err := os.MkdirAll(filepath.Join(o.Cache, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	p := filepath.Join(o.Cache, "partial", f.SHA256)
	if b != nil {
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

func TestFetchThenKept(t *testing.T) {
	s, o := serve(t), options(t)
	f := pinned("a", content, s.URL+"/file")
	e := fetched(t, one(f), o)
	if e.err != nil || e.states["a"] != work.Done {
		t.Fatal(e)
	}
	holds(t, o, content)
	if got := s.asked(); !slices.Equal(got, []string{"GET /file"}) {
		t.Errorf("asked %v", got)
	}
	st, _ := os.Stat(Path(o.Cache, f.SHA256))
	if st.Mode().Perm() != 0o644 || len(left(t, o)) != 1 {
		t.Errorf("%v, %v", st.Mode(), left(t, o))
	}
	e = fetched(t, one(f), o)
	if e.err != nil || e.states["a"] != work.Kept || len(s.asked()) != 0 {
		t.Errorf("again: %+v", e)
	}
	// A damaged file in the cache is not used, and a new one takes its place.
	if err := os.WriteFile(Path(o.Cache, f.SHA256), make([]byte, len(content)), 0o644); err != nil {
		t.Fatal(err)
	}
	e = fetched(t, one(f), o)
	if e.err != nil || e.states["a"] != work.Done {
		t.Errorf("damaged: %+v", e)
	}
	holds(t, o, content)
}

func TestResumeFromWhatAnEarlierRunLeft(t *testing.T) {
	whole := "GET /file bytes=1000-"
	for name, c := range map[string]struct {
		left  []byte
		asked []string
	}{
		"the rest is asked for":                 {content[:1000], []string{whole}},
		"a whole one is checked, not requested": {content, nil},
		"more than the file starts again":       {append(slices.Clone(content), 'x'), []string{"GET /file"}},
		"an empty one":                          {[]byte{}, []string{"GET /file"}},
		"wrong bytes start again":               {make([]byte, 1000), []string{whole, "GET /file"}},
		"a whole wrong one starts again":        {make([]byte, len(content)), []string{"GET /file"}},
	} {
		s, o := serve(t), options(t)
		f := pinned("a", content, s.URL+"/file")
		begun(t, o, f, c.left)
		if e := fetched(t, one(f), o); e.err != nil {
			t.Fatalf("%s: %v", name, e.err)
		}
		holds(t, o, content)
		if got := s.asked(); !slices.Equal(got, c.asked) || len(left(t, o)) != 1 {
			t.Errorf("%s: asked %v, left %v", name, got, left(t, o))
		}
	}
}

func TestServersThatAnswerAResumeWrongly(t *testing.T) {
	part := func(says string, b []byte) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Range", says)
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(b)
		}
	}
	all := len(content)
	for name, c := range map[string]struct {
		odd  http.HandlerFunc
		says string // "": it works
	}{
		"ignores Range": {func(w http.ResponseWriter, r *http.Request) {
			r.Header.Del("Range")
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(content))
		}, ""},
		"another start":    {part(fmt.Sprintf("bytes 0-%d/%d", all-1, all), content), "another part"},
		"no Content-Range": {part("", content[1000:]), "another part"},
		"a larger file":    {part(fmt.Sprintf("bytes 1000-%d/%d", all, all+1), append(content[1000:all:all], 'x')), "another part"},
		"a range past the end": {func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		}, "416"},
	} {
		s, o := serve(t), options(t)
		s.odd["/odd"] = c.odd
		f := pinned("a", content, s.URL+"/odd")
		p := begun(t, o, f, content[:1000])
		e := fetched(t, one(f), o)
		if c.says == "" {
			if e.err != nil {
				t.Errorf("%s: %v", name, e.err)
			}
			holds(t, o, content)
			continue
		}
		stop(t, e.err, c.says)
		if b, _ := os.ReadFile(p); !bytes.Equal(b, content[:1000]) {
			t.Errorf("%s: what had arrived was changed (%d bytes)", name, len(b))
		}
	}
}

func TestWrongBytesAreRefusedAndTheNextServerIsAsked(t *testing.T) {
	s, o := serve(t), options(t)
	s.files["/same-size"] = make([]byte, len(content))
	s.files["/larger"] = append(slices.Clone(content), 'x')
	s.odd["/endless"] = func(w http.ResponseWriter, _ *http.Request) { // no length, and one byte too much
		_, _ = w.Write(content)
		w.(http.Flusher).Flush()
		_, _ = w.Write([]byte("x"))
	}
	s.odd["/unasked"] = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusPartialContent) }
	for _, u := range []string{"/wrong", "/same-size", "/larger", "/endless", "/unasked", "/missing"} {
		f := pinned("a", content, s.URL+u)
		stop(t, fetched(t, one(f), o).err, "a could not be downloaded")
		if l := left(t, o); len(l) != 0 {
			t.Errorf("%s left %v", u, l)
		}
	}
	f := pinned("a", content, s.URL+"/same-size", s.URL+"/missing", s.URL+"/file")
	e := fetched(t, one(f), o)
	if e.err != nil || len(e.lines) != 2 {
		t.Errorf("%+v", e)
	}
	holds(t, o, content)
}

func TestAServerThatGoesQuiet(t *testing.T) {
	s, o := serve(t), options(t)
	o.stall = 150 * time.Millisecond
	var once sync.Once
	s.odd["/quiet"] = func(w http.ResponseWriter, r *http.Request) {
		quiet := false
		once.Do(func() { quiet = true })
		if !quiet {
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(content))
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(content)))
		_, _ = w.Write(content[:1<<20])
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}
	f := pinned("a", content, s.URL+"/quiet")
	e := fetched(t, one(f), o)
	if e.err != nil || !strings.Contains(strings.Join(e.lines, "\n"), "nothing arrived for 150ms") {
		t.Fatalf("%+v", e)
	}
	holds(t, o, content)
	if got := s.asked(); len(got) < 2 || !strings.HasPrefix(got[1], "GET /quiet bytes=") {
		t.Errorf("it did not go on from where it stopped: %v", got)
	}
	// Always quiet, with nothing sent: a few tries, then the person is told.
	o = options(t)
	o.stall = 20 * time.Millisecond
	s.odd["/dead"] = func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }
	stop(t, fetched(t, one(pinned("a", content, s.URL+"/dead")), o).err, "nothing arrived")
	if got := s.asked(); len(got) != 1+tries {
		t.Errorf("%d tries: %v", len(got), got)
	}
}

func TestRetries(t *testing.T) {
	s, o := serve(t), options(t)
	n := 0
	s.odd["/busy"] = func(w http.ResponseWriter, r *http.Request) {
		if n++; n < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(content))
	}
	if e := fetched(t, one(pinned("a", content, s.URL+"/busy")), o); e.err != nil || n != 3 {
		t.Errorf("%d requests, %v", n, e.err)
	}
	// A server that cannot resume and always breaks off at the same place must not be asked for ever.
	o, n = options(t), 0
	s.odd["/breaks"] = func(w http.ResponseWriter, _ *http.Request) {
		n++
		w.Header().Set("Content-Length", fmt.Sprint(len(content)))
		_, _ = w.Write(content[:100_000])
		panic(http.ErrAbortHandler)
	}
	f := pinned("a", content, s.URL+"/breaks")
	stop(t, fetched(t, one(f), o).err, "a could not be downloaded")
	if n > 4*tries {
		t.Errorf("%d requests", n)
	}
	if l := left(t, o); len(l) != 1 || l[0] != "partial/"+f.SHA256 {
		t.Errorf("a download that stopped is kept: %v", l)
	}
}

func TestAStoppedDownloadGoesOnNextTime(t *testing.T) {
	s, o := serve(t), options(t)
	s.odd["/slow"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(len(content)))
		_, _ = w.Write(content[:1<<20])
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}
	f := pinned("a", content, s.URL+"/slow")
	e := job(t, one(f), o, func(run *jobs.Run) error { return All(run, one(f), o) }, func(j *jobs.Job, ev work.Event) {
		if p, ok := ev.(work.Progress); ok && p.Phase == "downloading" && p.Done > 0 {
			j.Stop()
		}
	})
	if !errors.Is(e.err, work.ErrStopped) || e.states["a"] != work.Stopped {
		t.Fatalf("%+v", e)
	}
	st, err := os.Stat(filepath.Join(o.Cache, "partial", f.SHA256))
	if err != nil || st.Size() == 0 {
		t.Fatalf("nothing was kept: %v", err)
	}
	s.asked()
	delete(s.odd, "/slow")
	s.files["/slow"] = content
	if e := fetched(t, one(f), o); e.err != nil {
		t.Fatal(e.err)
	}
	holds(t, o, content)
	if got := s.asked(); !slices.Equal(got, []string{fmt.Sprintf("GET /slow bytes=%d-", st.Size())}) {
		t.Errorf("asked %v", got)
	}
}

func TestLinksInTheCache(t *testing.T) {
	s := serve(t)
	f := pinned("a", content, s.URL+"/file", s.URL+"/file")
	victim := filepath.Join(t.TempDir(), "victim")
	for name, link := range map[string]func(string, string) error{"symbolic": os.Symlink, "hard": os.Link,
		"pipe": func(_, p string) error { return unix.Mkfifo(p, 0o600) }} {
		if err := os.WriteFile(victim, content[:1000], 0o644); err != nil {
			t.Fatal(err)
		}
		o := options(t)
		p := begun(t, o, f, nil)
		if err := link(victim, p); err != nil {
			t.Fatal(err)
		}
		stop(t, fetched(t, one(f), o).err, p)
		if b, _ := os.ReadFile(victim); !bytes.Equal(b, content[:1000]) {
			t.Errorf("%s: the file behind the link was changed", name)
		}
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("%s: hao removed it", name)
		}
	}
	o := options(t)
	begun(t, o, f, nil)
	if err := os.WriteFile(victim, content, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, Path(o.Cache, f.SHA256)); err != nil {
		t.Fatal(err)
	}
	stop(t, fetched(t, one(f), o).err, "is a link")
	if got := s.asked(); len(got) != 0 {
		t.Errorf("asked %v", got)
	}
}

func TestACacheOthersCanWriteIsRefused(t *testing.T) {
	s := serve(t)
	f := pinned("a", content, s.URL+"/file")
	for _, where := range []string{"", "partial", "sha256"} {
		o := options(t)
		begun(t, o, f, nil)
		if err := os.Chmod(filepath.Join(o.Cache, where), 0o775); err != nil {
			t.Fatal(err)
		}
		stop(t, fetched(t, one(f), o).err, "only this account can write")
	}
	for _, where := range []string{"partial", "sha256"} {
		o := options(t)
		if err := os.MkdirAll(o.Cache, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(t.TempDir(), filepath.Join(o.Cache, where)); err != nil {
			t.Fatal(err)
		}
		stop(t, fetched(t, one(f), o).err, "is a link or not a folder")
	}
	if got := s.asked(); len(got) != 0 {
		t.Errorf("asked %v", got)
	}
}

func TestTwoHaosDoNotWriteOneFile(t *testing.T) {
	s, o := serve(t), options(t)
	f := pinned("a", content, s.URL+"/file")
	p, err := os.Create(begun(t, o, f, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if err := unix.Flock(int(p.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	stop(t, fetched(t, one(f), o).err, "another hao")
	// Two names for one file in the same release are one download.
	o = options(t)
	two := &Set{Files: []File{pinned("a", content, s.URL+"/file"), pinned("b", content, s.URL+"/file")}}
	s.asked()
	if e := fetched(t, two, o); e.err != nil || len(s.asked()) != 1 {
		t.Errorf("%+v", e)
	}
}

func TestTheLocalMirror(t *testing.T) {
	s := serve(t)
	f := pinned("a", content, s.URL+"/file")
	at := "/mirror/sha256/" + f.SHA256
	miss := "mirror miss a " + f.SHA256
	for name, c := range map[string]struct {
		served []byte // nil: not there
		strict bool
		asked  []string
		lines  []string
		says   string
	}{
		"a hit":                {content, false, []string{"GET " + at}, nil, ""},
		"a strict hit":         {content, true, []string{"GET " + at}, nil, ""},
		"a miss":               {nil, false, []string{"GET " + at, "GET /file"}, []string{miss}, ""},
		"a short copy":         {content[:100], false, []string{"GET " + at, "GET /file"}, []string{miss}, ""},
		"a strict miss":        {nil, true, []string{"GET " + at}, nil, f.SHA256},
		"wrong bytes":          {make([]byte, len(content)), false, []string{"GET " + at, "GET /file"}, []string{s.URL + at + ": it is not the file the release pins (its size or sha256 differs)"}, ""},
		"strict and wrong":     {make([]byte, len(content)), true, []string{"GET " + at}, nil, "it is not the file"},
		"strict and too short": {content[:100], true, []string{"GET " + at}, nil, "only 100"},
	} {
		o := options(t)
		o.Mirror, o.Strict = s.URL+"/mirror/", c.strict
		s.mu.Lock()
		delete(s.files, at)
		if c.served != nil {
			s.files[at] = c.served
		}
		s.mu.Unlock()
		e := fetched(t, one(f), o)
		if got := s.asked(); !slices.Equal(got, c.asked) || !slices.Equal(e.lines, c.lines) {
			t.Errorf("%s: asked %v, said %v", name, got, e.lines)
		}
		if c.says != "" {
			stop(t, e.err, c.says)
			if l := left(t, o); len(l) != 0 {
				t.Errorf("%s left %v", name, l)
			}
			continue
		}
		if e.err != nil {
			t.Errorf("%s: %v", name, e.err)
		}
		holds(t, o, content)
	}
	for _, bad := range []string{"http://[fe80::1%25en0]:8080", "http://[::1]:80", "ftp://127.0.0.1/", "127.0.0.1:80"} {
		o := options(t)
		o.Mirror = bad
		stop(t, fetched(t, one(f), o).err, "the local mirror cannot be used")
	}
	if newClient(true).Transport.(*http.Transport).Proxy != nil || newClient(false).Transport.(*http.Transport).Proxy == nil {
		t.Error("a proxy applies to the files' own servers and never to the mirror")
	}
}

func TestRedirects(t *testing.T) {
	s, o := serve(t), options(t)
	s.odd["/moved"] = func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/file", http.StatusFound) }
	f := pinned("a", content, s.URL+"/moved")
	begun(t, o, f, content[:1000])
	if e := fetched(t, one(f), o); e.err != nil || !slices.Contains(s.asked(), "GET /file bytes=1000-") {
		t.Error(e.err)
	}
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, content, 0o644); err != nil {
		t.Fatal(err)
	}
	s.odd["/local"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "file://"+secret)
		w.WriteHeader(http.StatusFound)
	}
	o = options(t)
	stop(t, fetched(t, one(pinned("a", content, s.URL+"/local")), o).err, "not safe")
	tls := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, s.URL+"/file", http.StatusFound) }))
	defer tls.Close()
	c := newClient(false)
	c.Transport = tls.Client().Transport
	if resp, err := c.Get(tls.URL); !errors.Is(err, errRedirect) {
		t.Errorf("from https to http: %v, %v", resp, err)
	}
}

func TestAnEmptyFile(t *testing.T) {
	s, o := serve(t), options(t)
	if e := fetched(t, one(pinned("a", nil, s.URL+"/none")), o); e.err != nil || len(left(t, o)) != 1 {
		t.Errorf("%+v", e)
	}
}

// release is a release.json with ENTRIES put over a good one.
func release(t *testing.T, change func(map[string]any)) []byte {
	t.Helper()
	sha := strings.Repeat("a", 64)
	entry := func(key, name string) map[string]any {
		return map[string]any{key: name, "url": "https://example.invalid/" + name, "size": 5, "sha256": sha}
	}
	in := entry("file", "in.tar")
	in["bundle"] = "hao-1.tar"
	boot := entry("file", "hao")
	boot["role"] = "bootstrap"
	bundle := entry("file", "hao-1.tar")
	bundle["members"] = []any{"in.tar"}
	r := map[string]any{"downloads": []any{entry("name", "installer")}, "assets": []any{in, boot, entry("file", "loose")}, "bundle": bundle}
	if change != nil {
		change(r)
	}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestWhatAReleasePins(t *testing.T) {
	s, err := Read(release(t, nil), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Files) != 2 || s.Files[0].Name != "installer" || s.Files[1].Name != "loose" || s.Archive.Name != "hao-1.tar" ||
		len(s.Members) != 1 || s.Members[0].URLs != nil {
		t.Errorf("%+v", s)
	}
	s, err = Read(release(t, nil), "/a folder")
	if err != nil || !slices.Equal(s.Archive.URLs, []string{"file:///a%20folder/hao-1.tar", "https://example.invalid/hao-1.tar"}) ||
		s.Files[1].URLs[0] != "file:///a%20folder/loose" || len(s.Files[0].URLs) != 1 {
		t.Errorf("%+v, %v", s, err)
	}
	first := func(r map[string]any, list string) map[string]any { return r[list].([]any)[0].(map[string]any) }
	for why, change := range map[string]func(map[string]any){
		"a path as sha256":         func(r map[string]any) { first(r, "downloads")["sha256"] = "../" + strings.Repeat("a", 61) },
		"upper case":               func(r map[string]any) { first(r, "downloads")["sha256"] = strings.Repeat("A", 64) },
		"a line end":               func(r map[string]any) { first(r, "downloads")["sha256"] = strings.Repeat("a", 63) + "\n" },
		"a line end after":         func(r map[string]any) { first(r, "downloads")["sha256"] = strings.Repeat("a", 64) + "\n" },
		"a path as name":           func(r map[string]any) { first(r, "downloads")["name"] = "../x" },
		"ftp":                      func(r map[string]any) { first(r, "downloads")["url"] = "ftp://127.0.0.1/x" },
		"a data mirror":            func(r map[string]any) { first(r, "downloads")["mirrors"] = []any{"data:,x"} },
		"no url":                   func(r map[string]any) { first(r, "downloads")["url"] = nil },
		"no size":                  func(r map[string]any) { delete(first(r, "downloads"), "size") },
		"a size below 0":           func(r map[string]any) { first(r, "downloads")["size"] = -1 },
		"half a byte":              func(r map[string]any) { first(r, "downloads")["size"] = 1.5 },
		"twice":                    func(r map[string]any) { r["downloads"] = append(r["downloads"].([]any), first(r, "downloads")) },
		"not a member":             func(r map[string]any) { r["bundle"].(map[string]any)["members"] = []any{} },
		"another bundle":           func(r map[string]any) { first(r, "assets")["bundle"] = "other.tar" },
		"no bundle":                func(r map[string]any) { delete(r, "bundle") },
		"a bundle with a path":     func(r map[string]any) { r["bundle"].(map[string]any)["file"] = "../hao-1.tar" },
		"an asset without its url": func(r map[string]any) { delete(r["assets"].([]any)[2].(map[string]any), "url") },
		"nothing":                  func(r map[string]any) { clear(r) },
	} {
		if s, err := Read(release(t, change), ""); err == nil {
			t.Errorf("%s: accepted as %+v", why, s)
		} else {
			stop(t, err, "release.json is damaged")
		}
	}
}

// bundle is a release whose two members are in one archive, staged in a folder; IN is what the archive holds instead.
func bundle(t *testing.T, in map[string][]byte) (s *Set, dir string, files map[string][]byte) {
	t.Helper()
	files = map[string][]byte{"kit.tar.gz": content, "shim.dylib": bytes.Repeat([]byte("shim"), 100)}
	if in == nil {
		in = files
	}
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for name, data := range in {
		if err := w.WriteHeader(&tar.Header{Name: name, Size: int64(len(data)), Mode: 0o644}); err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(data)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	dir = t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "hao 1.tar"), b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	a := pinned("hao 1.tar", b.Bytes(), "file://"+dir+"/hao%201.tar")
	return &Set{Archive: &a, Members: []File{pinned("kit.tar.gz", files["kit.tar.gz"]), pinned("shim.dylib", files["shim.dylib"])}}, dir, files
}

func unpacked(t *testing.T, s *Set, o Options) ended {
	t.Helper()
	return job(t, s, o, func(run *jobs.Run) error {
		if err := All(run, s, o); err != nil {
			return err
		}
		return run.Step(jobs.StepPlace, func(ctx context.Context, rep *work.Report) error { return Unpack(ctx, rep, s, o) })
	}, nil)
}

func TestMembersComeOutOfTheArchive(t *testing.T) {
	s, dir, files := bundle(t, nil)
	o := options(t)
	if e := unpacked(t, s, o); e.err != nil || e.states["hao 1.tar"] != work.Done {
		t.Fatalf("%+v", e)
	}
	for _, b := range files {
		holds(t, o, b)
	}
	if l := left(t, o); len(l) != 3 {
		t.Errorf("%v", l)
	}
	// All there: neither the archive nor a member is fetched or taken out again.
	_ = os.Remove(filepath.Join(dir, "hao 1.tar"))
	_ = os.Remove(Path(o.Cache, s.Archive.SHA256))
	if e := unpacked(t, s, o); e.err != nil || e.states["hao 1.tar"] != work.Kept {
		t.Errorf("%+v", e)
	}
}

func TestTheInstallCommandsArchiveIsUsedInPlace(t *testing.T) {
	s, dir, files := bundle(t, nil)
	o := options(t)
	o.Given = filepath.Join(dir, "verified")
	if err := os.Rename(filepath.Join(dir, "hao 1.tar"), o.Given); err != nil {
		t.Fatal(err)
	}
	if !o.CheckGiven(t.Context(), s) {
		t.Fatal("the pinned archive was not accepted")
	}
	if e := unpacked(t, s, o); e.err != nil {
		t.Fatal(e.err)
	}
	holds(t, o, files["shim.dylib"])
	if l := left(t, o); len(l) != 2 {
		t.Errorf("the archive was copied: %v", l)
	}
	// Anything else there is forgotten, and the archive is fetched as usual.
	if err := os.WriteFile(o.Given, []byte("something else"), 0o644); err != nil {
		t.Fatal(err)
	}
	given := o
	if o.CheckGiven(t.Context(), s); o.Given != "" {
		t.Error("another file was accepted")
	}
	o.Cache = t.TempDir()
	stop(t, unpacked(t, s, o).err, "hao 1.tar could not be downloaded")
	// Changed after CheckGiven: it is checked again when it is read.
	given.Cache = t.TempDir()
	stop(t, unpacked(t, s, given).err, "is not here, or was changed")
}

func TestAMemberThatIsNotThePinnedFile(t *testing.T) {
	for says, in := range map[string]map[string][]byte{
		"shim.dylib is not the pinned file":           {"kit.tar.gz": content, "shim.dylib": bytes.Repeat([]byte("evil"), 100)},
		"shim.dylib is not a file of the pinned size": {"kit.tar.gz": content, "shim.dylib": []byte("evil")},
		"shim.dylib is not in hao 1.tar":              {"kit.tar.gz": content},
	} {
		s, _, files := bundle(t, in)
		o := options(t)
		stop(t, unpacked(t, s, o).err, says)
		for _, l := range left(t, o) {
			if strings.HasPrefix(l, "partial/") || l == "sha256/"+digest(files["shim.dylib"]) {
				t.Errorf("%s: left %s", says, l)
			}
		}
	}
	s, dir, _ := bundle(t, nil)
	if err := os.WriteFile(filepath.Join(dir, "hao 1.tar"), []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	stop(t, unpacked(t, s, options(t)).err, "hao 1.tar could not be downloaded")
}

func TestFromEnv(t *testing.T) {
	t.Setenv("HAO_BUNDLE", " /b ")
	t.Setenv("HAO_MIRROR", "http://127.0.0.1:1")
	t.Setenv("HAO_MIRROR_STRICT", "yes")
	if o := FromEnv("/c"); o != (Options{Cache: "/c", Given: "/b", Mirror: "http://127.0.0.1:1"}) {
		t.Errorf("%+v", o)
	}
	t.Setenv("HAO_MIRROR_STRICT", "1")
	if !FromEnv("/c").Strict {
		t.Error("not strict")
	}
}

// slow serves content a part at a time: the first answer stops after HALF bytes until the request ends.
func slow(half int, began chan<- string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		began <- r.Header.Get("Range")
		if r.Header.Get("Range") != "" {
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(content))
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(content)))
		_, _ = w.Write(content[:half])
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}
}

func TestAPausedDownloadClosesItsConnectionAndGoesOnFromItsBytes(t *testing.T) {
	const half = 2 << 20
	s := serve(t)
	began, closed := make(chan string, 4), make(chan struct{})
	first := slow(half, began)
	s.odd["/slow"] = func(w http.ResponseWriter, r *http.Request) {
		first(w, r)
		if r.Header.Get("Range") == "" {
			close(closed)
		}
	}
	other := bytes.Repeat([]byte("other"), 1000)
	s.files["/other"] = other
	a, b := pinned("a", content, s.URL+"/slow"), pinned("b", other, s.URL+"/other")
	o := options(t)
	set := &Set{Files: []File{a, b}}
	var paused, resumed bool
	var states []work.State
	e := job(t, set, o, func(run *jobs.Run) error { return All(run, set, o) }, func(j *jobs.Job, ev work.Event) {
		switch ev := ev.(type) {
		case work.Progress:
			if ev.Step == jobs.GetStep("a") && ev.Done >= 1<<20 && !paused {
				paused = true
				j.Pause(ev.Step)
			}
		case work.Held:
			states = append(states, ev.State)
			if ev.State == work.Paused && !resumed {
				<-closed // the server sees that nobody reads any more
				resumed = true
				j.Resume(ev.Step)
			}
		}
	})
	if e.err != nil || e.states["a"] != work.Done || e.states["b"] != work.Done || !resumed {
		t.Fatalf("%v, %v, held %v", e.err, e.states, states)
	}
	if r := <-began; r != "" {
		t.Errorf("the first request asked for %q", r)
	}
	var from int
	if r := <-began; !strings.HasPrefix(r, "bytes=") {
		t.Errorf("the second request asked for %q", r)
	} else if _, err := fmt.Sscanf(r, "bytes=%d-", &from); err != nil || from < 1<<20 || from > half {
		t.Errorf("it went on from %d (%q)", from, r)
	}
	if got, err := os.ReadFile(filepath.Join(o.Cache, "sha256", digest(content))); err != nil || !bytes.Equal(got, content) {
		t.Errorf("the file is not right: %v", err)
	}
}

func TestNativeSourceKitSurvivesProfileAssetFiltering(t *testing.T) {
	pin := strings.Repeat("a", 64)
	k := map[string]any{"file": "sources.tar.gz", "size": 5, "sha256": pin, "url": "https://example.com/release.tar"}
	for _, tc := range []struct {
		name          string
		listed, wrong bool
	}{
		{"filtered", false, false}, {"listed", true, false}, {"disagreement", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assets := []any{map[string]any{"row": "efi_record", "file": "efi.json", "size": 5, "sha256": pin, "url": "https://example.com/efi.json"}}
			if tc.listed {
				source := map[string]any{"row": "hao_builder_kit", "role": "builder-kit", "file": "sources.tar.gz", "size": 5, "sha256": pin, "bundle": "release.tar", "url": "https://example.com/release.tar"}
				if tc.wrong {
					source["sha256"] = strings.Repeat("b", 64)
				}
				assets = append(assets, source)
			}
			data, err := json.Marshal(map[string]any{"assets": assets, "bootstrap": map[string]any{"kit": k}, "bundle": map[string]any{"file": "release.tar", "url": "https://example.com/release.tar", "size": 1024, "sha256": pin, "members": []string{"sources.tar.gz"}}})
			if err != nil {
				t.Fatal(err)
			}
			set, err := Read(data, "")
			if tc.wrong {
				if err == nil {
					t.Fatal("accepted disagreeing source pin")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if set.SourceKit == nil || set.SourceKit.SHA256 != pin || len(set.Members) != 1 || set.Members[0].Name != "sources.tar.gz" {
				t.Fatal(set)
			}
		})
	}
}
