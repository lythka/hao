package runtime

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Cryptexes is where an installed system has its cryptexes, under the System root.
const Cryptexes = "System/Volumes/Preboot/Cryptexes"

var cryptexName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,31}$`)

// Root is a release's System root with its cryptexes mounted on their own (hao_root.py). An IPSW ships the OS and
// App cryptexes as images of their own; Root puts them back where the system has them: every path under
// ROOT/System/Volumes/Preboot/Cryptexes/NAME is read from the folder given for NAME, and every recorded path is the
// one a tree with the cryptexes in place would give. Paths "in the tree" are host paths under ROOT's real path.
type Root struct {
	root, real string
	mounts     []mount
}

type mount struct{ point, dir string }

// NewRoot takes ROOT (any spelling) and the cryptex folders by name. A bad name or a missing folder is an error.
func NewRoot(root string, cryptexes map[string]string) (*Root, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	r := &Root{root: abs, real: realpath(root)}
	for name, dir := range cryptexes {
		if !cryptexName.MatchString(name) || dir == "" {
			return nil, fmt.Errorf("--cryptex %q: give NAME=DIR (e.g. OS=/Volumes/...)", name+"="+dir)
		}
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			return nil, fmt.Errorf("--cryptex %s: no folder %s", name, dir)
		}
		r.mounts = append(r.mounts, mount{Cryptexes + "/" + name, realpath(dir)})
	}
	slices.SortFunc(r.mounts, func(a, b mount) int {
		if c := strings.Compare(a.point, b.point); c != 0 {
			return c
		}
		return strings.Compare(a.dir, b.dir)
	})
	return r, nil
}

func isLink(p string) bool {
	st, err := os.Lstat(p)
	return err == nil && st.Mode()&os.ModeSymlink != 0
}

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// follow walks the absolute path P one name at a time, following every symbolic link (a missing name stays as
// written), reading each name through HOST.
func follow(p string, host func(string) string) string {
	todo, done, hops := strings.Split(p, "/"), "/", 0
	for len(todo) > 0 {
		c := todo[0]
		todo = todo[1:]
		if c == "" || c == "." {
			continue
		}
		if c == ".." {
			done = path.Dir(done)
			continue
		}
		next := path.Join(done, c)
		if h := host(next); hops <= 40 && isLink(h) {
			if t, err := os.Readlink(h); err == nil {
				hops++
				todo = append(strings.Split(t, "/"), todo...)
				if strings.HasPrefix(t, "/") {
					done = "/"
				}
				continue
			}
		}
		done = next
	}
	return done
}

// realpath is Python's os.path.realpath: P absolute, with every link followed as far as the names exist.
func realpath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	return follow(abs, func(s string) string { return s })
}

// rel gives P relative to ROOT (either spelling), and whether it is under it.
func (r *Root) rel(p string) (string, bool) {
	for _, base := range []string{r.real, r.root} {
		if p == base {
			return "", true
		}
		if b := strings.TrimRight(base, "/"); strings.HasPrefix(p, b+"/") {
			return p[len(b)+1:], true
		}
	}
	return "", false
}

// Host gives the host path of P, a path in the tree: the cryptex folder's file under a mount point, else P.
func (r *Root) Host(p string) string {
	if len(r.mounts) == 0 {
		return p
	}
	rel, ok := r.rel(path.Clean(p))
	for _, m := range r.mounts {
		if ok && (rel == m.point || strings.HasPrefix(rel, m.point+"/")) {
			return m.dir + rel[len(m.point):]
		}
	}
	return p
}

// Tree gives P (a host path) as a path in the tree: a file of a cryptex folder under its mount point, else P.
func (r *Root) Tree(p string) string {
	for _, m := range r.mounts {
		if p == m.dir || strings.HasPrefix(p, m.dir+"/") {
			return path.Join(r.real, m.point) + p[len(m.dir):]
		}
	}
	return p
}

// Resolve gives P with every symbolic link followed as in the tree, as a path in the tree.
func (r *Root) Resolve(p string) string {
	if len(r.mounts) == 0 {
		return realpath(p)
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = p
	}
	return follow(r.Tree(abs), r.Host)
}

// File gives the host file that P (a path in the tree, links and all) is.
func (r *Root) File(p string) string { return r.Host(r.Resolve(p)) }

// Relpath gives P (a path in the tree or a host path) resolved, relative to ROOT; it starts with ".." outside it.
func (r *Root) Relpath(p string) string {
	rel, err := filepath.Rel(r.real, r.Resolve(p))
	if err != nil {
		return "../" + p
	}
	return rel
}
