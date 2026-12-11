package vol

import (
	"io/fs"
	"os"
)

// Unlock takes the flags that stop a replacement (FlagsLocked) off NAME of ROOT, and off everything in it; links are not
// followed.
func Unlock(root *os.Root, name string) error {
	one := func(rel string) error {
		n, err := At(root, rel)
		if err != nil {
			return err
		}
		defer n.Close()
		st, err := n.Lstat()
		if err != nil || st.Flags&FlagsLocked == 0 {
			return err
		}
		return n.Chflags(st.Flags &^ FlagsLocked)
	}
	info, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return one(name)
	}
	// a locked folder cannot be changed inside: folders first, on the way down
	return fs.WalkDir(root.FS(), name, func(rel string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return one(rel)
	})
}
