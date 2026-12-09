// Package identity records which program the image re-signed ad hoc stands for which Apple-signed original: the Go
// form of patches/golden-gate-native-identities/src/native_identities.py and of
// patches/golden-gate-userspace/src/codeid_carrier.py.
//
// What macOS is told to trust is decided by pinned lists and nothing else. The programs that may get an Apple identity
// are the lines of programs.txt, compiled in; no caller names a program, a hash or an entitlement.
package identity

import (
	_ "embed"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// The reviewed list, a copy of patches/golden-gate-native-identities/src/programs.txt (a test holds them equal).
//
//go:embed programs.txt
var programsText string

// build is one pinned line: the original's cdhash, the edited program's content digest, its entitlements digest and
// its signing policy. The four must match one line together.
type build struct{ ref, digest, ents, policy string }

// program is what programs.txt says about one path.
type program struct {
	path, recipe string
	libs         []string // the inserted library paths, sorted
	arch         string   // the arm slice of a program hao runs through its stub; "" for a native program
	builds       []build
}

func (p *program) refs() []string {
	var out []string
	for _, b := range p.builds {
		if !slices.Contains(out, b.ref) {
			out = append(out, b.ref)
		}
	}
	slices.Sort(out)
	return out
}

var (
	fieldGap = regexp.MustCompile(`[\t\n\v\f\r ]{2,}|\t`)
	hex40    = regexp.MustCompile(`^[0-9a-f]{40}$`)
	hex64    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	libShape = regexp.MustCompile(`^/[^\t\n\v\f\r ][^\n]*$`)
)

// The arm slices a stub program's line may name, with cputype and cpusubtype.
var armArchs = map[string][2]uint32{"arm64e": {0x0100000c, 2}, "arm64": {0x0100000c, 0}}

// loadPrograms reads programs.txt: the programs in the order of their first lines. A program has one line per input
// build; every line of a program names the same recipe, libraries and arch.
func loadPrograms(text string) ([]*program, error) {
	var out []*program
	byPath := map[string]*program{}
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSuffix(line, "\r")
		head, _, _ := strings.Cut(line, "#")
		head = strings.Trim(head, "\t\n\v\f\r ")
		if head == "" {
			continue
		}
		words := fieldGap.Split(head, -1)
		var libs, arch, refs, digests, ents, policies []string
		for _, w := range words[min(2, len(words)):] {
			ok := false
			if w != "" {
				switch v := w[1:]; w[0] {
				case '+':
					if ok = libShape.MatchString(v); ok && !slices.Contains(libs, v) {
						libs = append(libs, v)
					}
				case '@':
					_, ok = armArchs[v]
					arch = append(arch, v)
				case '=':
					ok = hex40.MatchString(v)
					refs = append(refs, v)
				case '~':
					ok = hex64.MatchString(v)
					digests = append(digests, v)
				case '%':
					ok = hex64.MatchString(v)
					ents = append(ents, v)
				case '!':
					ok = hex64.MatchString(v)
					policies = append(policies, v)
				}
			}
			if !ok {
				return nil, fmt.Errorf("programs.txt: bad field %q: %s", w, line)
			}
		}
		if len(words) < 3 || len(refs) != 1 || len(digests) != 1 || len(ents) != 1 || len(policies) != 1 || len(arch) > 1 || len(arch) == 1 && len(libs) > 0 {
			return nil, fmt.Errorf("programs.txt: bad line (needs one each of =CDHASH ~DIGEST %%ENTITLEMENTS !POLICY, at most one @ARCH, and no +LIBRARY with it): %s", line)
		}
		slices.Sort(libs)
		one := ""
		if len(arch) == 1 {
			one = arch[0]
		}
		p := byPath[words[0]]
		if p == nil {
			p = &program{path: words[0], recipe: words[1], libs: libs, arch: one}
			byPath[words[0]] = p
			out = append(out, p)
		}
		if p.recipe != words[1] || !slices.Equal(p.libs, libs) || p.arch != one {
			return nil, fmt.Errorf("programs.txt: lines for %s differ in recipe, libraries or arch", words[0])
		}
		if b := (build{refs[0], digests[0], ents[0], policies[0]}); !slices.Contains(p.builds, b) {
			p.builds = append(p.builds, b)
		}
	}
	return out, nil
}
