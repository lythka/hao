package detect

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// The real proof: what the Python says (proof/reference.py, run just before by proof/compare.sh) against what this package
// says, for every model of OCLP's table, the releases and the fake Macs. HAO_DETECT_REFERENCE is the folder reference.py
// wrote.

type refComposed struct {
	Name, Support   string
	Packs, Deferred []string
	Notes, Kept     []string
	Overlay, Base   *string
	Target, Profile string
	Verdict         struct {
		Support, Line  string
		Works, Missing []string
	}
}

type refCompose struct {
	Error    string
	Composed *refComposed
	Fitted   *refComposed
	Assembly string
	Files    map[string]string
}

type refStop struct {
	What, Why, Left string
	Options         []string
}

type refChosen struct {
	Stop                  *refStop
	Crash                 string
	Assembly, Target, Set string
	Skip                  []string
	Release               string
	ReleaseBytes          int `json:"release_bytes"`
	Profile               *string
	Record                *struct {
		Model, Target, Assembly string
		Golden                  string `json:"golden_build"`
		Donor                   string `json:"donor_build"`
		Commit                  string `json:"hao_commit"`
		Unproven                []string
		Profile                 *string
	}
	Files map[string]string `json:"files"`
}

type refSaid struct {
	Argv  []string
	Out   string
	Fails bool
}

type reference struct {
	Top, Release string
	Models       int
	Compose      map[string]refCompose
	Chosen       map[string]refChosen
	Releases     map[string]string
	Macs         map[string]struct {
		Profile, Crash string
		Compose        refCompose
		Said           []refSaid
		Chosen         refChosen `json:"chosen release"`
		ChosenGeneric  refChosen `json:"chosen with-generic"`
	}
	ForModel map[string]*string `json:"for_model"`
	Named    string
	Private  map[string]struct{ Path, Why string }
}

func loadReference(t *testing.T) (*reference, *Tree) {
	t.Helper()
	dir := os.Getenv("HAO_DETECT_REFERENCE")
	if dir == "" {
		t.Skip("HAO_DETECT_REFERENCE is not set")
	}
	data, err := os.ReadFile(filepath.Join(dir, "reference.json"))
	if err != nil {
		t.Fatal(err)
	}
	var ref reference
	if err := json.Unmarshal(data, &ref); err != nil {
		t.Fatal(err)
	}
	tree, err := Open(ref.Top)
	if err != nil {
		t.Fatal(err)
	}
	return &ref, tree
}

func sum(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}

func sums(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			data, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			rel, _ := filepath.Rel(root, p)
			out[rel] = sum(data)
		}
		return nil
	})
	return out
}

func opt(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func summary(r *Target) *refComposed {
	out := &refComposed{Name: r.Name, Support: string(r.Support), Packs: r.Packs, Deferred: r.Deferred, Notes: r.Notes,
		Target: sum(r.TargetBytes), Profile: sum(r.ProfileBytes)}
	if r.Support == Composed || r.Support == Partial || r.Support == Unsupported && r.Kept != nil {
		out.Kept = r.Kept
	}
	if r.fitted {
		out.Overlay, out.Base = opt(r.Overlay), opt(r.Base)
	}
	v := r.Verdict()
	out.Verdict.Support, out.Verdict.Line, out.Verdict.Works, out.Verdict.Missing = string(v.Support), v.Line, v.Works, v.Missing
	return out
}

// alike compares two values as JSON: an empty list is a missing one.
func alike(t *testing.T, what string, got, want any) {
	t.Helper()
	norm := func(v any) any {
		data, _ := json.Marshal(v)
		var x any
		json.Unmarshal(data, &x)
		return prune(x)
	}
	if g, w := norm(got), norm(want); !reflect.DeepEqual(g, w) {
		gj, _ := json.MarshalIndent(g, "", " ")
		wj, _ := json.MarshalIndent(w, "", " ")
		t.Errorf("%s:\n Go     %s\n Python %s", what, gj, wj)
	}
}

func prune(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, x := range v {
			if x = prune(x); x != nil {
				out[strings.ToLower(k)] = x // a Go field's name and a JSON key are the same word
			}
		}
		return out
	case []any:
		if len(v) == 0 {
			return nil
		}
		for i := range v {
			v[i] = prune(v[i])
		}
	case string:
		if v == "" {
			return nil
		}
	}
	return v
}

func compareCompose(t *testing.T, tree *Tree, want refCompose, p *Profile, model string, golden bool) {
	t.Helper()
	r, err := tree.Compose(p, model, golden)
	if want.Error != "" {
		if err == nil || err.Error() != want.Error {
			t.Errorf("Go %v, Python refuses: %s", err, want.Error)
		}
		return
	}
	if err != nil {
		t.Errorf("Go refuses: %v", err)
		return
	}
	alike(t, "composed", summary(r), want.Composed)
	f, err := tree.Fit(r)
	if err != nil {
		t.Errorf("fit: %v", err)
		return
	}
	alike(t, "fitted", summary(f), want.Fitted)
	if f.Support != Composed && f.Support != Partial {
		if want.Files != nil {
			t.Errorf("Python wrote files for support %s", f.Support)
		}
		return
	}
	tree.Composed = t.TempDir()
	asm, err := tree.Materialize(f, false)
	if err != nil {
		t.Errorf("materialize: %v", err)
		return
	}
	folder := filepath.Join(tree.Composed, f.Name)
	if rel, _ := filepath.Rel(folder, asm); rel != want.Assembly {
		t.Errorf("assembly %s, Python %s", rel, want.Assembly)
	}
	alike(t, "the files written", sums(t, folder), want.Files)
}

func TestReferenceCompose(t *testing.T) {
	ref, tree := loadReference(t)
	if len(ref.Compose) < ref.Models+2 || ref.Models < 100 {
		t.Fatalf("the reference has %d cases for %d models", len(ref.Compose), ref.Models)
	}
	counts := map[string]int{}
	for name, want := range ref.Compose {
		model, golden := strings.CutSuffix(name, " composed")
		t.Run(name, func(t *testing.T) { compareCompose(t, tree, want, nil, model, !golden) })
		if want.Fitted != nil {
			counts[want.Fitted.Support]++
		}
	}
	t.Logf("%d cases, by support after fitting: %v", len(ref.Compose), counts)
}

// listing answers /bin/ls, which reads access lists, with this Mac's, and everything else with FAKE.
type listing struct{ fake engine.Host }

func (l listing) Run(ctx context.Context, argv ...string) ([]byte, error) {
	if argv[0] == "/bin/ls" {
		return engine.System{}.Run(ctx, argv...)
	}
	if l.fake == nil {
		return nil, errors.New("not asked for")
	}
	return l.fake.Run(ctx, argv...)
}

func fakeMac(said []refSaid) engine.Host {
	answers := map[string][]byte{}
	for _, s := range said {
		if !s.Fails {
			out, _ := base64.StdEncoding.DecodeString(s.Out)
			answers[strings.Join(s.Argv, "\x00")] = out
		}
	}
	return &engine.Fake{Answer: func(argv []string) ([]byte, bool) {
		out, ok := answers[strings.Join(argv, "\x00")]
		return out, ok
	}}
}

// What the app says in place of an option of the command line. An option that is not here fails the test.
var doFor = map[string]string{
	"choose a proven model instead":                                                                                 doChooseModel,
	"choose your Mac model instead":                                                                                 doChooseModel,
	"use a proven Mac (hao detect shows what it finds)":                                                             doChooseModel,
	"hao report writes what this Mac has, for a GitHub issue":                                                       doReport,
	"or a file: --profile mac.json (hao detect --out mac.json on that Mac)":                                         "",
	"or add --unproven to make it anyway (kept in the install record)":                                              "",
	"name one: --assembly NAME (pipeline/assemblies)":                                                               doAgain,
	"run the command from a folder on this Mac's own disk":                                                          doOwnDisk,
	"make that folder yours and not writable by others (chmod go-w), or use another":                                doOwnFolder,
	"a virtual machine, or a PC without its own OpenCore: the generic image, software graphics (--profile generic)": doGeneric,
	"a PC with its own OpenCore: see what hao would merge into it (create-installer --opencore EFI --dry-run)":      "",
	"or, to try it anyway, run the same command with --unproven: the install record keeps it":                       doTryOther,
	"to install it for testing, run the same command with --unproven: the install record keeps it":                  doGeneric,
	"name your Mac instead: --model MODEL, or --profile FILE from `hao detect` on it":                               doChooseModel,
	"a virtual machine or a PC without its own OpenCore: --profile generic":                                         doGeneric,
	"to make the blank image itself: hao build-image --profile blank":                                               "",
}

func wantDo(t *testing.T, options []string) []string {
	t.Helper()
	var out []string
	for _, o := range options {
		switch do, ok := doFor[o]; {
		case ok && do != "":
			out = append(out, do)
		case ok:
		case strings.HasPrefix(o, "one of: "):
			out = append(out, "One of: "+strings.TrimPrefix(o, "one of: "))
		case strings.HasPrefix(o, "report it: ") || strings.HasPrefix(o, "save a report"):
			out = append(out, doReport)
		case strings.HasPrefix(o, "or turn on ownership for that drive"):
			out = append(out, doOwnership)
		default:
			t.Errorf("the Python offers %q, which the app has no words for", o)
		}
	}
	return out
}

// What Go says where chosen.py ends with a traceback, which the app showed as "could not be found out".
func crashStop(t *testing.T, crash string, stop *work.Stop) {
	t.Helper()
	switch {
	case strings.HasPrefix(crash, "KeyError: 'generic'"), strings.HasPrefix(crash, "KeyError: 'golden-gate-26B131'"):
		if !strings.HasPrefix(stop.What, "this release has no image for ") {
			t.Errorf("Python %s; Go %v", crash, stop)
		}
	case strings.HasPrefix(crash, "FileNotFoundError: "): // a name that reads like a profile file's, and there is none
		if !strings.HasPrefix(stop.What, "no image profile ") {
			t.Errorf("Python %s; Go %v", crash, stop)
		}
	case strings.HasPrefix(crash, "ComposeError: this Mac is arm64, not an Intel Mac"):
		if stop.What != "hao cannot make an image for this Mac" || stop.Why != "this Mac is arm64, not an Intel Mac" {
			t.Errorf("Python %s; Go %v", crash, stop)
		}
	default:
		t.Errorf("Python ends with %s; Go: %v", crash, stop)
	}
}

func compareChosen(t *testing.T, tree *Tree, h engine.Host, release, kind, name string, want refChosen) string {
	t.Helper()
	tree.Composed = filepath.Join(realpath(t.TempDir()), "composed")
	place := func(s string) string {
		return strings.ReplaceAll(strings.ReplaceAll(s, tree.Composed, "{COMPOSED}"), tree.Top, "{TOP}")
	}
	got, err := tree.Choose(context.Background(), listing{h}, release, kind, name)
	var stop *work.Stop
	if err != nil && !errors.As(err, &stop) {
		t.Errorf("Go fails with something that is not a Stop: %v", err)
		return "error"
	}
	if stop != nil {
		if left := sums(t, tree.Composed); len(left) > 0 {
			t.Errorf("a stop left files behind: %v", left)
		}
		if stop.Left != untouched {
			t.Errorf("a stop that does not say what state things are in: %v", stop)
		}
	}
	switch {
	case want.Crash != "":
		if stop == nil {
			t.Errorf("Python ends with %s; Go answers", want.Crash)
			return "error"
		}
		crashStop(t, want.Crash, stop)
		return "a Stop where Python ends with a traceback"
	case want.Stop != nil:
		if stop == nil {
			t.Errorf("Python stops (%s); Go answers", want.Stop.What)
			return "error"
		}
		w := refStop{What: want.Stop.What, Why: want.Stop.Why, Left: want.Stop.Left, Options: wantDo(t, want.Stop.Options)}
		if strings.HasSuffix(w.What, ", the Mac is generic") && strings.HasPrefix(w.What, "assembly ") {
			// the generic image's stand-in model named as a Mac: Go says it in a person's words
			if !strings.HasPrefix(stop.What, "hao has no image of its own for ") || !reflect.DeepEqual(stop.Do, []string{doGeneric}) {
				t.Errorf("Python: %s; Go: %v", w.What, stop)
			}
			return "a Stop in other words"
		}
		if w.Left == "" { // the Python does not say; nothing was written
			w.Left = untouched
		}
		if len(w.Options) == 0 && len(stop.Do) == 1 && stop.Do[0] == doAgain { // nor what to do: hao's own files disagree
			w.Options = stop.Do
		}
		alike(t, "the stop", refStop{What: place(stop.What), Why: place(stop.Why), Left: stop.Left, Options: stop.Do}, w)
		return "the same Stop"
	case stop != nil:
		t.Errorf("Go stops (%v); Python answers", stop)
		return "error"
	}
	g := refChosen{Assembly: place(got.Assembly), Target: place(got.Target), Set: place(got.Set), Skip: got.Skip,
		Release: sum(got.Release), ReleaseBytes: len(got.Release), Profile: opt(got.View), Files: sums(t, tree.Composed)}
	r := got.Record
	want.Record.Assembly = strings.ReplaceAll(want.Record.Assembly, "{COMPOSED}", tree.Composed)
	alike(t, "the record", map[string]any{"model": r.Model, "target": r.Target, "assembly": r.Assembly, "golden_build": r.GoldenBuild,
		"donor_build": r.DonorBuild, "hao_commit": r.HaoCommit, "unproven": r.Unproven, "profile": r.Profile}, want.Record)
	want.Record, want.Profile = nil, viewOf(want)
	alike(t, "the answer", g, want)
	return "the same answer"
}

// viewOf is the image profile of a release's view; a release that is not a view may itself name one.
func viewOf(want refChosen) *string { return want.Profile }

func TestReferenceChosen(t *testing.T) {
	ref, tree := loadReference(t)
	counts := map[string]int{}
	for key, want := range ref.Chosen {
		part := strings.SplitN(key, "|", 3)
		t.Run(key, func(t *testing.T) {
			counts[part[0]+": "+compareChosen(t, tree, nil, ref.Releases[part[0]], part[1], part[2], want)]++
		})
	}
	t.Logf("%d cases: %v", len(ref.Chosen), counts)
}

func TestReferenceMacs(t *testing.T) {
	ref, tree := loadReference(t)
	for name, want := range ref.Macs {
		t.Run(name, func(t *testing.T) {
			f, err := Read(context.Background(), fakeMac(want.Said))
			if err != nil {
				t.Fatalf("this Mac was not read: %v (Python: %s)", err, want.Crash)
			}
			p, err := tree.Profile(f)
			if err != nil {
				t.Fatal(err)
			}
			p.Target, _, _ = forModel(tree.targets(), p.Model, nil)
			if got := string(p.File()); got != want.Profile {
				t.Errorf("the profile file differs:\n Go     %s\n Python %s", got, want.Profile)
			}
			compareCompose(t, tree, want.Compose, p, "", true)
			t.Log("this release: " + compareChosen(t, tree, fakeMac(want.Said), ref.Releases["release"], KindDetect, "", want.Chosen))
			t.Log("with the generic image: " + compareChosen(t, tree, fakeMac(want.Said), ref.Releases["with-generic"], KindDetect, "", want.ChosenGeneric))
		})
	}
	for model, want := range ref.ForModel {
		p, err := tree.ForModel(model)
		if err != nil {
			t.Fatal(err)
		}
		if (p == nil) != (want == nil) || p != nil && string(p.File()) != *want {
			t.Errorf("the profile for the model %s differs from Python's", model)
		}
	}
	if got := string(Named("MacBookPro10,2").File()); got != ref.Named {
		t.Errorf("a named model's profile differs:\n Go     %s\n Python %s", got, ref.Named)
	}
}

func TestReferencePrivate(t *testing.T) {
	ref, tree := loadReference(t)
	for name, want := range ref.Private {
		got, err := OthersCanChange(context.Background(), engine.System{}, want.Path, tree.EUID)
		if err != nil || got != want.Why {
			t.Errorf("%s (%s): Go %q %v, Python %q", name, want.Path, got, err, want.Why)
		}
	}
}
