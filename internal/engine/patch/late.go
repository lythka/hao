package patch

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
)

// LateCall is a late patch: the name of a function of the program and its arguments. The file it makes is the entry's
// path; nothing in a pack is code.
type LateCall struct {
	Name string         `json:"name"`
	Args map[string]any `json:"args"` // a string, a whole number (json.Number), true or false, or a list of strings
}

// ArgKind is the type of one argument of a late function.
type ArgKind uint8

// The types an argument can have.
const (
	ArgText    ArgKind = iota + 1 // any text of at most MaxReason bytes
	ArgPath                       // a plain relative path on the installed system
	ArgPaths                      // a list of them
	ArgName                       // a plain name: letters, digits, dot, dash, underscore, comma
	ArgNames                      // a list of them
	ArgSHA256                     // 64 hex digits
	ArgNumber                     // a whole number from 0 to 2^53
	ArgBool                       // true or false
	ArgChanges                    // the operations of a doc patch, as their JSON text
)

// Arg is one argument a late function takes.
type Arg struct {
	Name     string
	Kind     ArgKind
	Optional bool
	// Reads and Writes say that the installed path or paths this argument names are read or written by the function.
	Reads, Writes bool
	About         string
}

// LateSpec is what the program promises about one late function.
type LateSpec struct {
	Name  string
	About string
	Args  []Arg
	// Reads and Writes are installed paths the function always reads or writes, besides those its arguments name. The
	// entry's own path is always written and is not listed.
	Reads, Writes []string
}

// LateFuncs is the closed list of late functions. A pack that names another is refused when it is opened.
func LateFuncs() []LateSpec { return slices.Clone(lateFuncs) }

const bootKC = "System/Library/KernelCollections/BootKernelExtensions.kc"

var lateFuncs = []LateSpec{
	{Name: "cryptex.build", About: "one step of building a cryptex's content from the installed one: its caches cut, joined and signed again",
		Args: []Arg{
			{Name: "cryptex", Kind: ArgName, About: "os or app"},
			{Name: "step", Kind: ArgName, About: "the step, one of those the function has"},
			{Name: "reads", Kind: ArgPaths, Optional: true, Reads: true, About: "installed files the step reads besides the entry's path"},
		}},
	{Name: "cryptex.stub", About: "a launcher slice joined to a program inside a cryptex, checked against the result recorded when hao was made",
		Args: []Arg{
			{Name: "identifier", Kind: ArgName, About: "the program's signing identifier"},
			{Name: "stub", Kind: ArgPath, About: "the skeleton, by its name in hao-runtime's payload"},
			{Name: "stub_sha256", Kind: ArgSHA256},
			{Name: "source_sha256", Kind: ArgSHA256, About: "the program as it is in the cryptex"},
			{Name: "result_sha256", Kind: ArgSHA256},
		}},
	{Name: "hao.stamp", About: "the identity of the kernel collection this Mac boots, written into HaoExec",
		Args: []Arg{
			{Name: "kernel_collection", Kind: ArgPath, Reads: true},
			{Name: "section", Kind: ArgName, About: "SEGMENT,section that takes the identity"},
		}},
	{Name: "identities.record", About: "the code hashes of installed programs that were signed again, as the list hao-runtime reads",
		Args: []Arg{{Name: "programs", Kind: ArgPaths, Reads: true}}},
	{Name: "installed.check", About: "a check that installed files are the ones meant; it writes a record of what it saw",
		Args: []Arg{
			{Name: "paths", Kind: ArgPaths, Reads: true},
			{Name: "sha256", Kind: ArgNames, Optional: true, About: "the sha256 of each, in the same order, where it is known when hao is made"},
		}},
	{Name: "kc.bind", About: "OpenCore's kernel repairs worked out from the boot kernel collection linked on this Mac",
		Args: []Arg{
			{Name: "kernel_collection", Kind: ArgPath, Reads: true},
			{Name: "add", Kind: ArgNames, Optional: true, About: "kernel extensions of the partition that get an entry"},
		}},
	{Name: "kc.link", About: "a kernel collection linked around the Darwin 27 kernel",
		Args: []Arg{
			{Name: "collection", Kind: ArgName, About: "boot, system or auxiliary"},
			{Name: "arch", Kind: ArgName},
			{Name: "allow_missing_kdk", Kind: ArgBool, Optional: true},
		},
		Reads: []string{"System/Library/Kernels/kernel", "System/Library/Extensions", "System/Library/DriverExtensions", "Library/Extensions"}},
	{Name: "opencore.config", About: "changes by key and entry to the OpenCore configuration made for this Mac",
		Args: []Arg{
			{Name: "changes", Kind: ArgChanges},
			{Name: "kernel_collection", Kind: ArgPath, Optional: true, Reads: true, About: "for a change that is worked out from the linked collection"},
		}},
	{Name: "sign.adhoc", About: "an ad hoc signature for a file that is made during the build",
		Args: []Arg{
			{Name: "identifier", Kind: ArgName, Optional: true},
			{Name: "preserve", Kind: ArgNames, Optional: true, About: "identifier, entitlements, requirements, flags, runtime"},
			{Name: "entitlements_from", Kind: ArgPath, Optional: true, Reads: true},
		}},
}

// LateEnv is what a late function may touch: the installed system, by plain relative paths. The assembler gives one that
// allows only the paths the call declared.
type LateEnv interface {
	Open(path string) (io.ReaderAt, int64, error)
	// Create gives a new private file; it takes the name PATH when Commit is called and never otherwise.
	Create(path string) (LateFile, error)
}

// LateFile is a file a late function is writing.
type LateFile interface {
	io.Writer
	Commit() error
	Discard() error
}

// LateFunc is one late function. The functions themselves come with the assembler; this package holds none.
type LateFunc interface {
	Spec() LateSpec
	Run(ctx context.Context, env LateEnv, path string, call LateCall) error
}

var reArgName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.,-]{0,199}$`)

func lateSpec(name string) (LateSpec, bool) {
	for _, s := range lateFuncs {
		if s.Name == name {
			return s, true
		}
	}
	return LateSpec{}, false
}

// Check holds a call against the closed list: a known name, every needed argument, no other, each of its type.
func (c *LateCall) Check() error {
	spec, ok := lateSpec(c.Name)
	if !ok {
		return fmt.Errorf("late function %.40q is not one this hao has", c.Name)
	}
	if c.Args == nil {
		return fmt.Errorf("%s has no arguments object", spec.Name)
	}
	known := 0
	for _, a := range spec.Args {
		v, has := c.Args[a.Name]
		if !has {
			if !a.Optional {
				return fmt.Errorf("%s needs %s", spec.Name, a.Name)
			}
			continue
		}
		known++
		if !argFits(a.Kind, v) {
			return fmt.Errorf("%s: %s is not of its type", spec.Name, a.Name)
		}
	}
	if known != len(c.Args) {
		return fmt.Errorf("%s has an argument it does not take", spec.Name)
	}
	return nil
}

func argFits(kind ArgKind, v any) bool {
	text := func(v any, ok func(string) bool) bool {
		s, is := v.(string)
		return is && len(s) <= MaxReason && ok(s)
	}
	list := func(ok func(string) bool) bool {
		l, is := v.([]any)
		if !is || len(l) == 0 || len(l) > MaxEntries {
			return false
		}
		for _, x := range l {
			if !text(x, ok) {
				return false
			}
		}
		return true
	}
	switch kind {
	case ArgText:
		return text(v, func(s string) bool { return s != "" })
	case ArgPath:
		return text(v, PlainPath)
	case ArgPaths:
		return list(PlainPath)
	case ArgName:
		return text(v, reArgName.MatchString)
	case ArgNames:
		return list(reArgName.MatchString)
	case ArgSHA256:
		return text(v, reSHA.MatchString)
	case ArgNumber:
		n, is := v.(json.Number)
		if !is || len(n) > 16 || (n != "0" && strings.HasPrefix(string(n), "0")) {
			return false
		}
		for _, c := range n {
			if c < '0' || c > '9' {
				return false
			}
		}
		return n != ""
	case ArgBool:
		_, is := v.(bool)
		return is
	case ArgChanges:
		s, is := v.(string)
		if !is || len(s) > MaxIndex {
			return false
		}
		_, err := parseChanges([]byte(s))
		return err == nil
	}
	return false
}

// Reads and Writes are the installed paths the call declares, besides the entry's own path, which it writes.
func (c *LateCall) Reads() []string {
	return c.paths(func(a Arg) bool { return a.Reads }, func(s LateSpec) []string { return s.Reads })
}
func (c *LateCall) Writes() []string {
	return c.paths(func(a Arg) bool { return a.Writes }, func(s LateSpec) []string { return s.Writes })
}

func (c *LateCall) paths(pick func(Arg) bool, fixed func(LateSpec) []string) []string {
	spec, ok := lateSpec(c.Name)
	if !ok {
		return nil
	}
	out := slices.Clone(fixed(spec))
	for _, a := range spec.Args {
		if !pick(a) {
			continue
		}
		switch v := c.Args[a.Name].(type) {
		case string:
			out = append(out, v)
		case []any:
			for _, x := range v {
				if s, is := x.(string); is {
					out = append(out, s)
				}
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (c LateCall) clone() LateCall {
	args := make(map[string]any, len(c.Args))
	for k, v := range c.Args {
		if l, is := v.([]any); is {
			v = slices.Clone(l)
		}
		args[k] = v
	}
	c.Args = args
	return c
}
