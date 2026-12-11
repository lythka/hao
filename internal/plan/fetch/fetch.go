package fetch

import (
	"archive/tar"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sethvargo/go-retry"
	"golang.org/x/sys/unix"

	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/plan/jobs"
)

// Options is where files come from and go to.
type Options struct {
	Cache  string
	Given  string // the release's archive, when the install command has it already
	Mirror string // a local mirror asked first: MIRROR/sha256/HEX
	Strict bool   // only the mirror: a file it lacks is an error

	stall time.Duration // how long a server may be quiet
	pause time.Duration // the wait before the first retry; it doubles
}

// tries is how often a source is tried again without getting any further.
const tries = 4

// FromEnv is the options for CACHE with what the environment says: HAO_BUNDLE, HAO_MIRROR and HAO_MIRROR_STRICT=1.
func FromEnv(cache string) Options {
	return Options{Cache: cache, Given: strings.TrimSpace(os.Getenv("HAO_BUNDLE")), Mirror: strings.TrimSpace(os.Getenv("HAO_MIRROR")),
		Strict: os.Getenv("HAO_MIRROR_STRICT") == "1"}
}

// CheckGiven forgets a Given that is not S's archive, and reports whether it is. Then the plan needs no step for the
// archive, and All does not fetch it.
func (o *Options) CheckGiven(ctx context.Context, s *Set) bool {
	if a, err := openGiven(ctx, *o, s, func(int64) {}); err == nil && a != nil {
		a.Close()
		return true
	}
	o.Given = ""
	return false
}

// source is one place a file comes from.
type source struct {
	url    string
	mirror bool
	client *http.Client
}

type fetcher struct {
	Options
	cache          *cache
	origin, nearby *http.Client
}

func (o Options) open() (*fetcher, error) {
	if o.stall == 0 {
		o.stall = time.Minute
	}
	if o.pause == 0 {
		o.pause = time.Second
	}
	if o.Mirror != "" {
		// An address with a zone (fe80::1%en0) does not survive every tool hao hands the mirror to.
		u, err := url.Parse(o.Mirror)
		if err != nil || usable(o.Mirror) != nil || strings.ContainsAny(u.Host, "[%") {
			return nil, &work.Stop{What: "the local mirror cannot be used", Why: fmt.Sprintf("HAO_MIRROR is %q", o.Mirror),
				Left: "nothing was downloaded", Do: []string{"set it to an IPv4 address such as http://192.168.64.1:8765, or unset it"}, Err: err}
		}
	}
	c, err := openCache(o.Cache)
	if err != nil {
		if stop := local("the download folder", err); stop != nil {
			return nil, stop
		}
		return nil, err
	}
	return &fetcher{Options: o, cache: c, origin: newClient(false), nearby: newClient(true)}, nil
}

func (w *fetcher) Close() {
	w.origin.CloseIdleConnections()
	w.nearby.CloseIdleConnections()
	w.cache.Close()
}

// All runs a step for every file of S, work.GetStep(its name): downloaded and checked, or Kept when it is there already. The
// archive has one too, unless Given is set (CheckGiven). Its members are taken out by Unpack. The largest are begun first. The
// person can pause each one: its connection closes, and it goes on from the bytes that are there.
func All(run *jobs.Run, s *Set, o Options) error {
	w, err := o.open()
	if err != nil {
		return err
	}
	defer w.Close()
	same := map[string]chan struct{}{} // two names for one file: the second waits, and finds it there
	type sized struct {
		jobs.Item
		size int64
	}
	var steps []sized
	add := func(f File, fn func(context.Context, *work.Report) error) {
		if same[f.SHA256] == nil {
			same[f.SHA256] = make(chan struct{}, 1)
		}
		one := same[f.SHA256]
		steps = append(steps, sized{jobs.Item{ID: jobs.GetStep(f.Name), Fn: func(ctx context.Context, rep *work.Report) error {
			select {
			case one <- struct{}{}:
			case <-ctx.Done(): // the other one may be paused
				return context.Cause(ctx)
			}
			defer func() { <-one }()
			return fn(ctx, rep)
		}}, f.Size})
	}
	for _, f := range s.Files {
		add(f, func(ctx context.Context, rep *work.Report) error { return w.get(ctx, rep, f) })
	}
	if s.Archive != nil && o.Given == "" {
		add(*s.Archive, func(ctx context.Context, rep *work.Report) error {
			if missing, err := w.missing(ctx, rep, s.Members); err != nil || len(missing) == 0 {
				rep.Keep()
				return err
			}
			return w.get(ctx, rep, *s.Archive)
		})
	}
	slices.SortStableFunc(steps, func(a, b sized) int { return cmp.Compare(b.size, a.size) })
	items := make([]jobs.Item, len(steps))
	for i, s := range steps {
		items[i] = s.Item
	}
	return run.Queue(jobs.DownloadsAtOnce, items...)
}

// missing is which of FILES are not in the cache, whole and right. It is one counted phase.
func (w *fetcher) missing(ctx context.Context, rep *work.Report, files []File) ([]File, error) {
	var total int64
	for _, f := range files {
		if p, _ := w.cache.cached(f); p != nil {
			if st, err := p.Stat(); err == nil && st.Size() == f.Size {
				total += f.Size
			}
			p.Close()
		}
	}
	rep.Phase("checking", total)
	var out []File
	for _, f := range files {
		ok, err := w.cache.has(ctx, f, rep.Add)
		if err != nil {
			return nil, w.failed(ctx, f.Name, err)
		}
		if !ok {
			out = append(out, f)
		}
	}
	return out, nil
}

// failed is ERR as the person sees it: the job's own end, a Stop for a fault on this Mac, or ERR.
func (w *fetcher) failed(ctx context.Context, name string, err error) error {
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	if stop := local(name, err); stop != nil {
		return stop
	}
	return err
}

// get puts F in the cache from its first source that has it.
func (w *fetcher) get(ctx context.Context, rep *work.Report, f File) error {
	rep.Item(f.Name)
	if missing, err := w.missing(ctx, rep, []File{f}); err != nil || len(missing) == 0 {
		rep.Keep()
		return err
	}
	var from []source
	if w.Mirror != "" {
		from = append(from, source{strings.TrimRight(w.Mirror, "/") + "/sha256/" + f.SHA256, true, w.nearby})
	}
	for _, u := range f.URLs {
		from = append(from, source{u, false, w.origin})
	}
	var why []error
	for _, s := range from {
		err := w.from(ctx, rep, f, s)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil || local(f.Name, err) != nil {
			return w.failed(ctx, f.Name, err)
		}
		var wrong *wrongBytes
		refused := errors.As(err, &wrong)
		switch {
		case s.mirror && w.Strict:
			return &work.Stop{What: f.Name + " could not be downloaded",
				Why:  fmt.Sprintf("the mirror did not give the pinned file %s (%s): %v", f.SHA256, s.url, err),
				Left: "no other server was asked (HAO_MIRROR_STRICT=1)", Do: []string{"put the file on the mirror, or unset HAO_MIRROR_STRICT"}, Err: err}
		case s.mirror && !refused:
			rep.Log(work.Info, "mirror miss "+f.Name+" "+f.SHA256)
		default:
			rep.Log(work.Warn, s.url+": "+err.Error())
		}
		why = append(why, fmt.Errorf("%s: %w", s.url, err))
	}
	stop := &work.Stop{What: f.Name + " could not be downloaded", Why: "no server gave the pinned file", Left: "the files that arrived are kept",
		Do: []string{"check the internet connection and try again: hao goes on from where it stopped"}, Err: errors.Join(why...)}
	if len(why) > 0 {
		stop.Why = why[len(why)-1].Error()
	}
	return stop
}

// from downloads F from S, going on from what an earlier run left, checks it and puts it in place. Wrong bytes are
// removed; a download that only stopped is kept.
func (w *fetcher) from(ctx context.Context, rep *work.Report, f File, s source) error {
	p, err := w.cache.partial(f, false)
	if err != nil {
		return err
	}
	defer p.Close()
	resumed := size(p) > 0
	for {
		rep.Phases(2)
		rep.Phase("downloading", f.Size)
		restarted, err := w.receive(ctx, rep, p, f, s)
		resumed = resumed && !restarted
		var wrong *wrongBytes
		if err == nil {
			rep.Phase("checking", f.Size)
			err = w.cache.place(ctx, p, f, rep.Add)
			if errors.As(err, &wrong) && resumed {
				// The fault may be in what was there before, from another run or server.
				rep.Log(work.Warn, f.Name+": what an earlier run left was not right; starting again")
				if err := p.Truncate(0); err != nil {
					return err
				}
				resumed = false
				continue
			}
		}
		if err != nil && (errors.As(err, &wrong) || size(p) == 0 || s.mirror && w.Strict && ctx.Err() == nil) {
			w.cache.drop(p, f)
		}
		return err
	}
}

// receive adds what is missing of F to P, trying S again as long as that gets further. It reports whether it had to start
// the file again.
func (w *fetcher) receive(ctx context.Context, rep *work.Report, p *os.File, f File, s source) (restarted bool, err error) {
	failed, best := 0, size(p)
	wait := func(uint64) (time.Duration, bool) { return w.pause << (failed - 1), failed > tries }
	once := func(ctx context.Context) error {
		rep.Set(size(p), f.Size)
		return transfer(ctx, s.client, s.url, p, f.Size, w.stall, rep.Add)
	}
	return restarted, retry.Do(ctx, wait, func(ctx context.Context) error {
		err := once(ctx)
		if errors.Is(err, errNoResume) {
			restarted = true
			if err := p.Truncate(0); err != nil {
				return err
			}
			err = once(ctx)
		}
		if err == nil || ctx.Err() != nil || !temporary(err) {
			return err
		}
		further := size(p) > best
		if failed++; further {
			best, failed = size(p), 1
		}
		if s.mirror && !further {
			return err // a mirror that does not answer is a miss, not worth waiting for
		}
		rep.Log(work.Info, fmt.Sprintf("%s: %v", s.url, err))
		return retry.RetryableError(err)
	})
}

func size(p *os.File) int64 {
	st, err := p.Stat()
	if err != nil {
		return 0
	}
	return st.Size()
}

// openGiven is the copy of S's archive the install command has, when it is the pinned one; else nil.
func openGiven(ctx context.Context, o Options, s *Set, count func(int64)) (*os.File, error) {
	if o.Given == "" || s.Archive == nil {
		return nil, nil
	}
	a, err := os.OpenFile(o.Given, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil
	}
	if ok, err := matches(ctx, a, *s.Archive, count); !ok {
		a.Close()
		return nil, err
	}
	return a, nil
}

// Unpack takes S's members out of the archive into the cache, each checked by its own size and sha256; the archive itself
// is the Given one, or the one All fetched. It has two counted phases: the members that are there, then the rest.
func Unpack(ctx context.Context, rep *work.Report, s *Set, o Options) error {
	if len(s.Members) == 0 {
		return nil
	}
	w, err := o.open()
	if err != nil {
		return err
	}
	defer w.Close()
	missing, err := w.missing(ctx, rep, s.Members)
	if err != nil || len(missing) == 0 {
		return err
	}
	total := s.Archive.Size
	want := map[string]File{}
	for _, f := range missing {
		total += 2 * f.Size // written, then read back
		want[f.Name] = f
	}
	rep.Phase("unpacking", total)
	a, err := openGiven(ctx, o, s, rep.Add)
	if err == nil && a == nil {
		rep.Set(0, total)
		if a, err = w.cache.cached(*s.Archive); err == nil && a != nil {
			var ok bool
			if ok, err = matches(ctx, a, *s.Archive, rep.Add); !ok {
				a.Close()
				a = nil
			}
		}
	}
	if err != nil {
		return w.failed(ctx, s.Archive.Name, err)
	}
	if a == nil {
		return &work.Stop{What: "hao's own files could not be unpacked", Why: s.Archive.Name + " is not here, or was changed",
			Left: "the other downloads are kept", Do: []string{"try again: hao downloads it again"}}
	}
	defer a.Close()
	bad := func(why string) error {
		return &work.Stop{What: "hao's own files could not be unpacked", Why: why + " in " + s.Archive.Name, Left: "the wrong file was not kept",
			Do: []string{"report this: the release itself is wrong"}}
	}
	for r := tar.NewReader(io.NewSectionReader(a, 0, s.Archive.Size)); len(want) > 0; {
		h, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return bad("there is a damaged entry (" + err.Error() + ")")
		}
		f, ok := want[h.Name]
		if !ok {
			continue
		}
		rep.Item(f.Name)
		if h.Typeflag != tar.TypeReg || h.Size != f.Size {
			return bad(f.Name + " is not a file of the pinned size")
		}
		err = w.take(ctx, rep, r, f)
		var wrong *wrongBytes
		if errors.As(err, &wrong) {
			return bad(f.Name + " is not the pinned file")
		}
		if err != nil {
			return w.failed(ctx, f.Name, err)
		}
		delete(want, f.Name)
	}
	for name := range want {
		return bad(name + " is not")
	}
	return nil
}

// take copies the member F from R into the cache. It is never resumed: a half one is removed.
func (w *fetcher) take(ctx context.Context, rep *work.Report, r io.Reader, f File) error {
	p, err := w.cache.partial(f, true)
	if err != nil {
		return err
	}
	defer p.Close()
	if _, err = work.Copy(ctx, p, r, rep.Add); err == nil {
		err = w.cache.place(ctx, p, f, rep.Add)
	}
	if err != nil {
		w.cache.drop(p, f)
	}
	return err
}
