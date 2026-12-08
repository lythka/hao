package engine

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// An image is a bundle `hao build-image` made: a folder holding IMAGE, index.bin and stream.NNN
// (src/installer/ssdimg/streamfile.py), the one format the USB installer, the SSD and the NetBoot server carry. The
// app keeps its own list of them (images.json beside tui.json): which profile built each one and the last check.
// The bundle on disk stays the truth: a record whose folder is gone shows as missing, a bundle the list does not know
// (built by the hao CLI) shows as found.

// ImageRec is what the app remembers about an image it built or checked.
type ImageRec struct {
	Name        string    `json:"name"`
	Path        string    `json:"path"`
	Model       string    `json:"model,omitempty"`
	Packs       []string  `json:"packs,omitempty"`
	Dev         bool      `json:"dev,omitempty"`     // a dev-layer pack is in it: bench images only
	Profile     string    `json:"profile,omitempty"` // the profile file it was built from (the app's copy)
	SharedCache string    `json:"shared_cache,omitempty"`
	Release     string    `json:"release,omitempty"`
	Built       time.Time `json:"built,omitempty"`
	Verified    *Verdict  `json:"verified,omitempty"`
}

// Verdict is the last check of an image's chunks (`ssdimg bundle-check`).
type Verdict struct {
	At   time.Time `json:"at"`
	OK   bool      `json:"ok"`
	Text string    `json:"text,omitempty"`
}

// ImageIndex is the list on disk.
type ImageIndex struct {
	Images []ImageRec `json:"images"`
}

// LoadImageIndex reads PATH; a missing or unreadable file is an empty list (the bundles are still found by Scan).
func LoadImageIndex(path string) ImageIndex {
	var x ImageIndex
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &x)
	}
	return x
}

// Save writes the list, through a temporary file so a crash never leaves half a list.
func (x ImageIndex) Save(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(x, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".new"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Put adds or replaces the record with REC's path.
func (x *ImageIndex) Put(rec ImageRec) {
	for i := range x.Images {
		if x.Images[i].Path == rec.Path {
			x.Images[i] = rec
			return
		}
	}
	x.Images = append(x.Images, rec)
}

// Drop forgets the record with PATH.
func (x *ImageIndex) Drop(path string) {
	out := x.Images[:0]
	for _, r := range x.Images {
		if r.Path != path {
			out = append(out, r)
		}
	}
	x.Images = out
}

// Find returns the record with PATH, or nil.
func (x *ImageIndex) Find(path string) *ImageRec {
	for i := range x.Images {
		if x.Images[i].Path == path {
			return &x.Images[i]
		}
	}
	return nil
}

// ImageInfo is a bundle's IMAGE file: key=value lines (streamfile.py write_bundle).
type ImageInfo map[string]string

// ReadImageInfo reads DIR/IMAGE.
func ReadImageInfo(dir string) (ImageInfo, error) {
	f, err := os.Open(filepath.Join(dir, "IMAGE"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	kv := ImageInfo{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), "="); ok {
			kv[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	if kv["format"] == "" {
		return nil, errors.New("IMAGE has no format line")
	}
	return kv, sc.Err()
}

// Int is a numeric key, or 0.
func (kv ImageInfo) Int(k string) int64 {
	n, _ := strconv.ParseInt(kv[k], 10, 64)
	return n
}

// Image is one row of the image list: the app's record and what the bundle says, merged.
type Image struct {
	ImageRec
	Info    ImageInfo // nil when the folder is gone or holds no bundle
	Present bool
	Known   bool  // the app has a record of it (it built or checked it)
	Bytes   int64 // the bundle's size on disk (its stream files)
}

// Where is the folder a list of images is read from: hao-images in the home folder, or a drive.
type Where struct {
	Label, Path string
}

// ImageRoots are the places hao build-image puts bundles: this Mac's HOME/hao-images (builder.HOME_IMAGES) and
// the top of each mounted external drive, as hao offers them (builder.external_volumes: diskutil says not
// Internal). A volume diskutil cannot describe is left out.
func ImageRoots(ctx context.Context, h Host, home string) []Where {
	out := []Where{{"this Mac", filepath.Join(home, "hao-images")}}
	vols, _ := os.ReadDir("/Volumes")
	for _, v := range vols {
		p := filepath.Join("/Volumes", v.Name())
		if fi, err := os.Lstat(p); err != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
			continue
		}
		info, err := plistOf(ctx, h, "diskutil", "info", "-plist", p)
		if err != nil || info.Bool("Internal") || !info.Bool("WritableVolume") {
			continue
		}
		out = append(out, Where{v.Name(), p})
	}
	return out
}

// ScanImages lists every bundle one level under each root and merges the index: records without a folder show as
// missing, bundles without a record as found. Sorted by name.
func ScanImages(roots []Where, x ImageIndex) []Image {
	seen := map[string]bool{}
	var out []Image
	for _, r := range roots {
		ents, _ := os.ReadDir(r.Path)
		for _, e := range ents {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			dir := filepath.Join(r.Path, e.Name())
			info, err := ReadImageInfo(dir)
			if err != nil {
				continue
			}
			im := Image{Info: info, Present: true, Bytes: streamBytes(dir)}
			if rec := x.Find(dir); rec != nil {
				im.ImageRec, im.Known = *rec, true
			} else {
				im.ImageRec = ImageRec{Name: e.Name(), Path: dir, Model: info["model"]}
			}
			im.Name = e.Name()
			if im.Model == "" {
				im.Model = info["model"]
			}
			seen[dir] = true
			out = append(out, im)
		}
	}
	for _, rec := range x.Images {
		if !seen[rec.Path] {
			info, err := ReadImageInfo(rec.Path) // a drive that is not one of the roots any more, or gone
			out = append(out, Image{ImageRec: rec, Info: info, Present: err == nil, Known: true, Bytes: streamBytes(rec.Path)})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out
}

func streamBytes(dir string) int64 {
	var n int64
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if fi, err := e.Info(); err == nil && !e.IsDir() {
			n += fi.Size()
		}
	}
	return n
}

// imageName is netboot-server.py's rule for a bundle's id (tools/hao/src/netboot.py BUNDLE_ID): the NetBoot server
// offers nothing else, and hao build-image --name refuses anything else.
var imageName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._,+-]{0,99}$`)

// ImageNameProblem says why NAME cannot name an image, or "".
func ImageNameProblem(name string) string {
	switch {
	case name == "":
		return "give it a name"
	case !imageName.MatchString(name):
		return "letters, digits and . _ , + - only, starting with a letter or digit (the NetBoot server's rule)"
	case strings.HasSuffix(name, ".new") || strings.HasSuffix(name, ".old"):
		return "names ending .new or .old are kept for rebuilding"
	}
	return ""
}

// SuggestImageName is the name an image is offered: dev or standard, the Mac, the macOS 27 build, e.g.
// dev-MacBookPro9.2-26B131. The comma of a model identifier becomes a dot.
func SuggestImageName(dev bool, model, build string) string {
	kind := "standard"
	if dev {
		kind = "dev"
	}
	parts := []string{kind}
	for _, p := range []string{model, build} {
		if p = clean(p); p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, "-")
}

func clean(s string) string {
	var b strings.Builder
	for _, r := range strings.ReplaceAll(s, ",", ".") {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '+', r == '-':
			b.WriteRune(r)
		}
	}
	return b.String()
}

// UniqueImageName adds -2, -3, ... when NAME is taken in TAKEN.
func UniqueImageName(name string, taken func(string) bool) string {
	if !taken(name) {
		return name
	}
	for i := 2; ; i++ {
		if n := fmt.Sprintf("%s-%d", name, i); !taken(n) {
			return n
		}
	}
}

// StepLayer is the layer the assembler announces in a line of its output: golden-image.py prints "STEP NAME" as
// each layer starts (Image.step), and hao passes the assembler's output through as it runs.
func StepLayer(text string) (string, bool) {
	t := strings.TrimSpace(text)
	if !strings.HasPrefix(t, "STEP ") {
		return "", false
	}
	name := strings.TrimSpace(strings.TrimPrefix(t, "STEP "))
	if name == "" || strings.ContainsAny(name, " \t") {
		return "", false
	}
	return name, true
}
