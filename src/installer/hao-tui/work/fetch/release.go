// Package fetch downloads the files a release pins into the cache the rest of hao reads: CACHE/sha256/HEX for files that
// are whole and checked, CACHE/partial/HEX for ones still arriving.
package fetch

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// File is one pinned file. It is the one the release names, or it is not used.
type File struct {
	Name   string
	URLs   []string // the publisher's, then mirrors; none for a member of the archive
	Size   int64
	SHA256 string
}

// Set is what a release pins. Every file is downloaded whole.
type Set struct {
	Files     []File // each with a URL of its own
	Archive   *File  // the release's own archive
	SourceKit *File  // authenticated recipe sources for native kit assembly
	Members   []File // the files that come out of it
}

type entry struct {
	Name, File, URL, SHA256, Role, Bundle, Row string
	Size                                       *int64
	Mirrors                                    []string
}

func (e entry) file(name string) (File, error) {
	f := File{Name: name, URLs: append([]string{e.URL}, e.Mirrors...), SHA256: e.SHA256, Size: -1}
	if e.Size != nil {
		f.Size = *e.Size
	}
	return f, f.check()
}

// Read is what RELEASE, the bytes of a release.json that was checked (work/trust), pins. The install script is not in it:
// it is what started hao. FROM, when set, is a folder or a URL that is asked for the release's own files first: a staged
// release that is not published yet.
func Read(release []byte, from string) (*Set, error) {
	var r struct {
		Downloads, Assets []entry
		Bootstrap         struct{ Kit *entry }
		Bundle            *struct {
			entry
			Members []string
		}
	}
	if err := json.Unmarshal(release, &r); err != nil {
		return nil, damaged(err)
	}
	staged := func(f File) File {
		if from != "" {
			base := from
			if !strings.Contains(from, "://") {
				abs, _ := filepath.Abs(from)
				base = (&url.URL{Scheme: "file", Path: filepath.ToSlash(abs)}).String()
			}
			f.URLs = append([]string{strings.TrimRight(base, "/") + "/" + url.PathEscape(f.Name)}, f.URLs...)
		}
		return f
	}
	s := &Set{}
	seen := map[string]bool{}
	once := func(f File) error {
		if seen[f.Name] {
			return damaged(fmt.Errorf("%s is listed twice", f.Name))
		}
		seen[f.Name] = true
		return nil
	}
	if r.Bundle != nil {
		a, err := r.Bundle.file(r.Bundle.File)
		if err != nil {
			return nil, damaged(err)
		}
		a = staged(a)
		s.Archive = &a
	}
	// The bootstrap has already unpacked its kit, but native edits use the
	// original authenticated spec bytes. The same cache handles each member.
	if slices.ContainsFunc(r.Assets, func(a entry) bool { return a.Row == "efi_record" }) {
		k := r.Bootstrap.Kit
		if k == nil {
			return nil, damaged(errors.New("the OpenCore record release has no signed source kit"))
		}
		source, err := k.file(k.File)
		if err != nil {
			return nil, damaged(err)
		}
		s.SourceKit = &source
		if i := slices.IndexFunc(r.Assets, func(a entry) bool { return a.File == k.File }); i >= 0 {
			a := r.Assets[i]
			if a.SHA256 != source.SHA256 || a.Size == nil || *a.Size != source.Size || a.Role == "bootstrap" {
				return nil, damaged(errors.New("the source kit asset differs from its bootstrap pin"))
			}
		} else {
			asset := *k
			if r.Bundle != nil {
				asset.Bundle = r.Bundle.File
			}
			r.Assets = append(r.Assets, asset)
		}
	}
	for _, d := range r.Downloads {
		f, err := d.file(d.Name)
		if err != nil {
			return nil, damaged(err)
		}
		if err := once(f); err != nil {
			return nil, err
		}
		s.Files = append(s.Files, f)
	}
	for _, a := range r.Assets {
		if a.Role == "bootstrap" {
			continue
		}
		if a.Bundle != "" {
			if s.Archive == nil || a.Bundle != s.Archive.Name || !slices.Contains(r.Bundle.Members, a.File) {
				return nil, damaged(fmt.Errorf("%q names an archive that does not list it", a.File))
			}
			a.URL, a.Mirrors = r.Bundle.URL, nil // it has no source of its own
		}
		f, err := a.file(a.File)
		if err != nil {
			return nil, damaged(err)
		}
		if err := once(f); err != nil {
			return nil, err
		}
		if a.Bundle != "" {
			f.URLs = nil
			s.Members = append(s.Members, f)
		} else {
			s.Files = append(s.Files, staged(f))
		}
	}
	if len(s.Files)+len(s.Members) == 0 {
		return nil, damaged(fmt.Errorf("it names no files"))
	}
	return s, nil
}

var hex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (f File) check() error {
	switch {
	case f.Name == "" || f.Name == "." || f.Name == ".." || strings.ContainsAny(f.Name, "/\\\x00"):
		return fmt.Errorf("%q is not a plain file name", f.Name)
	case !hex64.MatchString(f.SHA256):
		return fmt.Errorf("%s has a sha256 that is not 64 lower-case hex digits", f.Name)
	case f.Size < 0:
		return fmt.Errorf("%s has no size", f.Name)
	}
	for _, u := range f.URLs {
		if err := usable(u); err != nil {
			return fmt.Errorf("%s: %w", f.Name, err)
		}
	}
	return nil
}

func usable(u string) error {
	p, err := url.Parse(u)
	if err == nil && (p.Scheme == "file" && p.Path != "" || (p.Scheme == "https" || p.Scheme == "http") && p.Host != "") {
		return nil
	}
	return fmt.Errorf("its URL %q is not https, http or file", u)
}

func damaged(err error) error {
	return &work.Stop{What: "release.json is damaged", Why: err.Error(), Left: "nothing was downloaded",
		Do: []string{"download the release again from its GitHub release page"}, Err: err}
}
