package root

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/plan/jobs"
)

func startIn(dir string, run *jobs.Run) (jobs.Privileged, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return start(run, "to erase the drive", filepath.Join(dir, "sudo"), self)
}

func TestThePassword(t *testing.T) {
	for _, c := range []struct {
		name, mode string
		answers    []string
		wrong      []string // what each question said about the one before
		what       string   // how Start failed
	}{
		{name: "right", answers: []string{password}, wrong: []string{""}},
		{name: "wrong once", answers: []string{"tr0ub4dor", password}, wrong: []string{"", "That password was not accepted."}},
		{name: "wrong three times", answers: []string{"wr0ng-a", "wr0ng-b", "wr0ng-c"}, wrong: []string{"", "That password was not accepted.", "That password was not accepted."},
			what: "the administrator password was not accepted"},
		{name: "closed", answers: []string{""}, wrong: []string{""}, what: "the administrator password was not given"},
		{name: "closed after a wrong one", answers: []string{"wr0ng-a", ""}, wrong: []string{"", "That password was not accepted."}, what: "the administrator password was not given"},
		{name: "two lines", answers: []string{"correct\nhorse", password}, wrong: []string{"", "That is not a password of this Mac."}},
		{name: "already allowed", mode: "allowed"},
		{name: "no administrator", mode: "guest", answers: []string{password}, wrong: []string{""}, what: "this account may not erase a drive"},
		{name: "sudo cannot ask", mode: "broken", answers: []string{password}, wrong: []string{""}, what: "hao could not become administrator"},
		{name: "sudo refuses", mode: "nobody", what: "hao could not become administrator"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, p := stage(t, c.mode), &person{answers: c.answers}
			err := job(t, p, func(run *jobs.Run, _ context.Context, _ *work.Report) error {
				h, err := startIn(dir, run)
				if err == nil {
					err = h.Close()
				}
				return err
			})
			if c.what == "" {
				must(t, err)
				if !exists(filepath.Join(dir, "helper-ended")) {
					t.Error("Close returned before the helper had ended")
				}
			} else if s := stopped(t, err); s.What != c.what || s.Left != untouched {
				t.Errorf("%+v", s)
			}
			if len(p.asked) != len(c.wrong) {
				t.Fatalf("asked %d times, not %d", len(p.asked), len(c.wrong))
			}
			want := 0 // the app closes its question on this: only for a password that was right
			if c.what == "" && len(c.answers) > 0 {
				want = 1
			}
			if p.let != want {
				t.Errorf("accepted %d times, not %d", p.let, want)
			}
			for i, a := range p.asked {
				if a.Kind != work.AskPassword || a.Wrong != c.wrong[i] || a.Text != "to erase the drive" {
					t.Errorf("question %d: %+v", i, a)
				}
			}
			ran, _ := os.ReadFile(filepath.Join(dir, "ran"))
			for _, secret := range append([]string{password}, c.answers...) {
				if secret != "" && (strings.Contains(string(ran), secret) || strings.Contains(p.log(), secret)) {
					t.Errorf("%q is in sudo's arguments or environment, or in the job's events", secret)
				}
			}
			if !strings.Contains(string(ran), `"-k","-S","-p","hao-asks-`) || strings.Contains(string(ran), "HOME=") || strings.Contains(string(ran), "SUDO_ASKPASS") {
				t.Errorf("sudo was started with %s", ran)
			}
		})
	}
}

// A person who is away longer than sudo waits still answers the question they see.
func TestAnAnswerAfterSudoGaveUpGoesToANewSudo(t *testing.T) {
	dir := stage(t, "slow")
	p := &person{answers: []string{password}}
	p.before = func(int) {
		until(t, "sudo gives up", func() bool { return exists(filepath.Join(dir, "gave-up")) })
	}
	must(t, job(t, p, func(run *jobs.Run, _ context.Context, _ *work.Report) error {
		_, err := startIn(dir, run)
		return err // the end of the job closes it
	}))
	if len(p.asked) != 1 {
		t.Errorf("asked %d times", len(p.asked))
	}
	if !exists(filepath.Join(dir, "helper-ended")) {
		t.Error("the job ended before the helper")
	}
}

func TestStoppingTheJobClosesTheQuestion(t *testing.T) {
	dir, p := stage(t, ""), &person{}
	plan := work.Plan{Layers: []work.Layer{{ID: "l"}}, Steps: []work.Step{{ID: step, Layer: "l"}}}
	j := jobs.Begin(t.Context(), plan, func(r *jobs.Run) error {
		return r.Step(step, func(context.Context, *work.Report) error { _, err := startIn(dir, r); return err })
	})
	p.before = func(int) { j.Stop() }
	p.follow(j)
	err := j.Wait()
	if s := stopped(t, err); !errors.Is(err, work.ErrStopped) || s.Left != untouched {
		t.Errorf("%+v", s)
	}
	<-p.asked[0].Gone()
}

func TestTheHelperIsOnlyForTheApp(t *testing.T) {
	r, w, err := os.Pipe()
	must(t, err)
	defer r.Close()
	defer w.Close()
	null, err := os.Open(os.DevNull)
	must(t, err)
	defer null.Close()
	for _, c := range []struct {
		name      string
		uid, euid int
		sudo      string
		in, out   *os.File
		ok        bool
	}{
		{"by sudo", 0, 0, "501", r, w, true},
		{"not root", 501, 501, "501", r, w, false},
		{"set-uid", 501, 0, "501", r, w, false},
		{"root itself", 0, 0, "", r, w, false},
		{"root through sudo", 0, 0, "0", r, w, false},
		{"odd user", 0, 0, "-501", r, w, false},
		{"no pipe in", 0, 0, "501", null, w, false},
		{"no pipe out", 0, 0, "501", r, null, false},
	} {
		if by, err := allowed(c.uid, c.euid, c.sudo, c.in, c.out); (err == nil) != c.ok || c.ok && by != 501 {
			t.Errorf("%s: %d, %v", c.name, by, err)
		}
	}
	// by hand, for real
	self, err := os.Executable()
	must(t, err)
	out, err := exec.Command(self, rootCommand).CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(string(out), "the app starts by itself") {
		t.Errorf("%v: %s", err, out)
	}
}

// talk starts a helper and sends it IN, all at once.
func talk(t *testing.T, in string) (string, int) {
	t.Helper()
	dir := stage(t, "")
	self, err := os.Executable()
	must(t, err)
	cmd := exec.Command(self, rootCommand)
	cmd.Env = []string{"HAO_TEST=" + dir}
	cmd.Stdin = strings.NewReader(in)
	out, _ := cmd.CombinedOutput()
	return string(out), cmd.ProcessState.ExitCode()
}

func TestTheHelperEndsAtTheFirstMessageItDoesNotKnow(t *testing.T) {
	for _, in := range []string{
		password + "\n", // what sudo would leave in the pipe if it did not read it
		`"` + password + `"` + "\n",
		`{"id":1,"op":"erase","shell":"rm"}` + "\n",
		`{"id":1,"op":"run"}` + "\n",
		`{"id":1,"op":"eject"}{"id":2,"op":"eject"}` + "\n",
		`{"id":1,"op":"erase"}` + "\n",
		`{"id":1,"op":"eject","erase":{"disk":"disk0"}}` + "\n",
		`{"id":0,"op":"eject"}` + "\n",
		`{"id":1,"op":"data","size":99999999}` + "\n",
		`{"id":1,"op":"eject"`,
	} {
		out, code := talk(t, in)
		if code != 2 {
			t.Errorf("%q: exit %d: %s", in, code, out)
		}
		if strings.Contains(out, password) || strings.Contains(out, "horse") {
			t.Errorf("the helper repeats %q: %s", in, out)
		}
	}
	if out, code := talk(t, ""); code != 0 || !strings.Contains(out, `"hello"`) {
		t.Errorf("exit %d: %s", code, out)
	}
}

func TestAMessageIsOneStrictLine(t *testing.T) {
	long := strings.Repeat("x", maxLine)
	for _, in := range []string{"{}", "{}{}\n", "[]\n", "\n", `{"ID":1,"id":"1"}` + "\n", `{"nothing":1}` + "\n", `{"op":"` + long + `"}` + "\n"} {
		var q request
		if err := newWire(strings.NewReader(in), io.Discard).next(&q); err != errNotOurs {
			t.Errorf("%.40q: %v", in, err)
		}
	}
	var b bytes.Buffer
	c := newWire(&b, &b)
	must(t, c.send(request{ID: 3, Op: opData, Size: 4}, []byte("a\nb{")))
	must(t, c.send(request{ID: 4, Op: opEject}, nil))
	var q request
	must(t, c.next(&q))
	data, err := c.data(q.Size)
	if err != nil || string(data) != "a\nb{" {
		t.Errorf("%q, %v", data, err)
	}
	q = request{}
	if err := c.next(&q); err != nil || q.ID != 4 || q.Op != opEject {
		t.Errorf("%+v, %v", q, err)
	}
	if err := c.next(&q); err != io.EOF {
		t.Error(err)
	}
}

func TestAnEraseRequestIsChecked(t *testing.T) {
	good := func() *eraseRequest {
		q := &eraseRequest{Disk: "disk4", Minimum: 1, Sources: []string{"/person/hao"}, BootMB: 2000}
		q.Expect.Path, q.Expect.Size = "IODeviceTree:/x", 1
		return q
	}
	must(t, good().check())
	for name, spoil := range map[string]func(*eraseRequest){
		"slice":           func(q *eraseRequest) { q.Disk = "disk4s1" },
		"path":            func(q *eraseRequest) { q.Disk = "/dev/disk4" },
		"option":          func(q *eraseRequest) { q.Disk = "-all" },
		"two":             func(q *eraseRequest) { q.Disk = "disk4\ndisk5" },
		"no identity":     func(q *eraseRequest) { q.Expect.Path = "" },
		"no size":         func(q *eraseRequest) { q.Expect.Size = 0 },
		"negative":        func(q *eraseRequest) { q.Minimum = -1 },
		"small startup":   func(q *eraseRequest) { q.BootMB = 0 },
		"large startup":   func(q *eraseRequest) { q.BootMB = 1 << 30 },
		"option as path":  func(q *eraseRequest) { q.Sources = []string{"-x"} },
		"relative":        func(q *eraseRequest) { q.Sources = []string{"hao"} },
		"dots":            func(q *eraseRequest) { q.Sources = []string{"/a/../b"} },
		"too many":        func(q *eraseRequest) { q.Sources = make([]string, 65) },
		"two in one path": func(q *eraseRequest) { q.Sources = []string{"/a\n/b"} },
	} {
		q := good()
		if spoil(q); q.check() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if (*eraseRequest)(nil).check() == nil {
		t.Error("nothing: accepted")
	}
}
