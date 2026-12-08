package fetch

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/cavaliergopher/grab/v3"
)

var (
	errNoResume = errors.New("the server sent the whole file instead of the rest")
	errRedirect = errors.New("the server sent hao to an address that is not safe")
)

// status is an answer other than the file.
type status int

func (s status) Error() string {
	return fmt.Sprintf("the server answered %d %s", int(s), http.StatusText(int(s)))
}

// otherFile is a server that has something else under the name: what arrived earlier is still good.
type otherFile string

func (o otherFile) Error() string { return string(o) }

// stalled is a server that went quiet.
type stalled time.Duration

func (s stalled) Error() string { return fmt.Sprintf("nothing arrived for %s", time.Duration(s)) }

// transfer adds the rest of URL's SIZE bytes to the open file P, with grab. COUNT gets the bytes once they are written.
//
// grab opens its file by name and would follow a link there, so it is given /dev/fd/N: that is P itself, which the cache
// has opened and checked. What else grab does not do is done here: checking what a server answers to a resume
// (answers), a server that goes quiet (the timer), and the sha256, which the cache computes afterwards and counts.
func transfer(ctx context.Context, client *http.Client, u string, p *os.File, size int64, stall time.Duration, count func(int64)) error {
	st, err := p.Stat()
	if err != nil || st.Size() == size {
		return err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	quiet := time.AfterFunc(stall, func() { cancel(stalled(stall)) })
	defer quiet.Stop()
	req, err := grab.NewRequest(fmt.Sprintf("/dev/fd/%d", p.Fd()), u)
	if err != nil {
		return err
	}
	req = req.WithContext(ctx)
	req.Size = size
	req.BufferSize = 1 << 20
	req.NoCreateDirectories = true
	req.IgnoreRemoteTime = true
	req.IgnoreBadStatusCodes = true // answers reads them
	// grab calls the limiter after each write: that is when bytes count.
	req.RateLimiter = written(func(n int) { quiet.Reset(stall); count(int64(n)) })
	c := &grab.Client{HTTPClient: &answers{client: client, have: st.Size(), size: size}, UserAgent: "hao"}
	err = c.Do(req).Err()
	if why := context.Cause(ctx); err != nil && why != nil {
		return why // "nothing arrived for 1m0s", not "context canceled"
	}
	return err
}

type written func(n int)

func (w written) WaitN(_ context.Context, n int) error { w(n); return nil }

// answers is the network as grab sees it, and checks what comes back before a byte of it is written.
type answers struct {
	client     *http.Client
	have, size int64
}

func (a *answers) Do(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodHead {
		// grab asks first whether it can resume. The release has the size, and the answer to the real request says
		// the rest; some servers do not answer HEAD at all.
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Accept-Ranges": {"bytes"}},
			ContentLength: a.size, Body: http.NoBody, Request: req}, nil
	}
	if a.have == 0 {
		req.Header.Del("Range")
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, err
	}
	if err := a.check(resp); err != nil {
		resp.Body.Close()
		return nil, err
	}
	resp.Body = &capped{ReadCloser: resp.Body, left: a.size - a.have, size: a.size}
	return resp, nil
}

func (a *answers) check(resp *http.Response) error {
	switch {
	case resp.StatusCode == http.StatusOK && a.have > 0:
		return errNoResume
	case resp.StatusCode == http.StatusOK:
	case resp.StatusCode == http.StatusPartialContent && a.have > 0:
		want := fmt.Sprintf("bytes %d-%d/", a.have, a.size-1)
		if r := resp.Header.Get("Content-Range"); r != want+fmt.Sprint(a.size) && r != want+"*" {
			return otherFile(fmt.Sprintf("the server sent another part of the file than hao asked for (%.60q)", r))
		}
	default:
		return status(resp.StatusCode)
	}
	if n := resp.ContentLength; n > a.size-a.have {
		return &wrongBytes{fmt.Sprintf("the server's file has more than the %d bytes the release pins", a.size)}
	} else if n >= 0 && n < a.size-a.have {
		return otherFile(fmt.Sprintf("the server's file has only %d of the %d bytes the release pins", a.have+n, a.size))
	}
	return nil
}

// capped stops a server that did not say how much it sends and sends too much.
type capped struct {
	io.ReadCloser
	left, size int64
}

func (c *capped) Read(b []byte) (int, error) {
	n, err := c.ReadCloser.Read(b)
	if c.left -= int64(n); c.left < 0 {
		return 0, &wrongBytes{fmt.Sprintf("the server sent more than the %d bytes the release pins", c.size)}
	}
	return n, err
}

// newClient is the HTTP client for a file's own servers, or for the local MIRROR, which no proxy is between.
func newClient(mirror bool) *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DisableCompression = true // the pinned bytes, not a form of them made on the way
	if mirror {
		t.Proxy = nil
	}
	t.RegisterProtocol("file", http.NewFileTransportFS(os.DirFS("/")))
	return &http.Client{Transport: t, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) >= 10 || !safer(via[len(via)-1].URL, r.URL) {
			return errRedirect
		}
		return nil
	}}
}

// safer allows http to https, and the same scheme; never away from https, or to a file of this Mac.
func safer(from, to *url.URL) bool {
	return to.Scheme == "https" && from.Scheme != "file" || from.Scheme == "http" && to.Scheme == "http"
}

// temporary reports an error that may be gone on the next try.
func temporary(err error) bool {
	var code status
	if errors.As(err, &code) {
		return code == http.StatusRequestTimeout || code == http.StatusTooManyRequests || code >= 500
	}
	var other otherFile
	var wrong *wrongBytes
	var cert *tls.CertificateVerificationError
	var path *fs.PathError
	return !errors.As(err, &other) && !errors.As(err, &wrong) && !errors.As(err, &cert) && !errors.As(err, &path) && !errors.Is(err, errRedirect)
}
