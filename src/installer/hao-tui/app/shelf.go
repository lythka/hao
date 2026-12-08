package app

import (
	"context"
	"io"
	"os"
	"path/filepath"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
)

// Shelf is where the app keeps its images: the list (images.json beside tui.json), a copy of the profile each image
// was built from, and the places hao build-image puts bundles. Images, Make installer and NetBoot read it.
type Shelf struct {
	Dir   string                // ~/Library/Application Support/hao
	Home  string                // the user's home folder: its hao-images is this Mac's place for images
	Host  engine.Host           // asks diskutil which volumes are external drives
	Roots func() []engine.Where // where bundles are looked for; engine.ImageRoots when nil
}

// NewShelf keeps its list in DIR and looks for images under HOME and on the mounted external drives.
func NewShelf(dir, home string, h engine.Host) *Shelf { return &Shelf{Dir: dir, Home: home, Host: h} }

func (s *Shelf) indexPath() string { return filepath.Join(s.Dir, "images.json") }

// Places are where an image can go and where images are looked for. It asks diskutil: run it off the update loop.
func (s *Shelf) Places() []engine.Where {
	if s.Roots != nil {
		return append([]engine.Where{{Label: "this Mac", Path: filepath.Join(s.Home, "hao-images")}}, s.Roots()...)
	}
	h := s.Host
	if h == nil {
		h = engine.System{}
	}
	return engine.ImageRoots(context.Background(), h, s.Home)
}

// Index is the list as saved.
func (s *Shelf) Index() engine.ImageIndex { return engine.LoadImageIndex(s.indexPath()) }

// Scan is the places and every image in them, with the ones the list remembers.
func (s *Shelf) Scan() ([]engine.Where, []engine.Image) {
	places := s.Places()
	return places, engine.ScanImages(places, s.Index())
}

// Put records an image.
func (s *Shelf) Put(rec engine.ImageRec) error {
	x := s.Index()
	x.Put(rec)
	return x.Save(s.indexPath())
}

// Drop forgets the image at PATH.
func (s *Shelf) Drop(path string) error {
	x := s.Index()
	x.Drop(path)
	return x.Save(s.indexPath())
}

// KeepProfile copies the profile an image is built from, so a rebuild uses the same choice even after Configure
// changes. It returns the copy's path.
func (s *Shelf) KeepProfile(name, from string) (string, error) {
	dir := filepath.Join(s.Dir, "images")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	in, err := os.Open(from)
	if err != nil {
		return "", err
	}
	defer in.Close()
	to := filepath.Join(dir, name+".profile.json")
	out, err := os.Create(to + ".new")
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return "", err
	}
	if err := out.Close(); err != nil {
		return "", err
	}
	return to, os.Rename(to+".new", to)
}

// AppDir is ~/Library/Application Support/hao, where tui.json and images.json live.
func AppDir() string { return filepath.Dir(PrefsPath()) }
