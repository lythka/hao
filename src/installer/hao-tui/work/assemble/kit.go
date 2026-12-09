package assemble

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
)

// The relocatable kit (pipeline/kit.py): KIT/kit.json holds the assembler's configuration with two placeholders instead
// of absolute paths, and names no target. Render adds either the raw image LOCAL/target.img or the whole disk to erase.
const (
	Schema   = 1
	kitToken = "${KIT}"
	// localToken stands for a writable folder on a disk the assembly does not erase: its copies of the source, Python,
	// hooks and posts, and its work folder.
	localToken = "${LOCAL}"
)

// pythonDirs are the kit's CPython folders by machine.
var pythonDirs = map[string]string{"arm64": "py", "x86_64": "py-x86_64"}

// PythonDir is the kit folder with the CPython for MACHINE (uname -m).
func PythonDir(machine string) (string, error) {
	if d, ok := pythonDirs[machine]; ok {
		return d, nil
	}
	return "", fmt.Errorf("no kit Python for machine %q (kits carry arm64, x86_64)", machine)
}

// Kit is a staged kit, read and not yet rendered.
type Kit struct {
	Dir    string
	config *object
}

// ReadKit reads DIR/kit.json. A link in its place is not followed.
func ReadKit(dir string) (*Kit, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("%s has no kit.json: %w", dir, err)
	}
	defer root.Close()
	f, err := openPlain(root, "kit.json")
	if err != nil {
		return nil, fmt.Errorf("%s has no kit.json: %w", dir, err)
	}
	defer f.Close()
	data, err := readAll(f, 64<<20)
	if err != nil {
		return nil, err
	}
	v, err := decodeJSON(data)
	if err != nil {
		return nil, fmt.Errorf("kit.json is not JSON: %w", err)
	}
	top, _ := v.(*object)
	if n, _ := top.get("schema").(json.Number); top == nil || n.String() != "1" {
		return nil, fmt.Errorf("kit.json schema %s, this hao reads %d", dumps(top.get("schema"), -1, false), Schema)
	}
	if top.obj("config") == nil {
		return nil, errors.New("kit.json has no configuration")
	}
	return &Kit{Dir: dir, config: top.obj("config")}, nil
}

// Rendering is where a kit is assembled and into what.
type Rendering struct {
	Local string // a writable folder outside the kit, on a disk the assembly does not erase
	// Disk is the whole disk to erase ("disk0"); empty: the raw image LOCAL/target.img.
	Disk        string
	ConfirmDisk string // the disk's name once more, as the person typed it
	Policy      engine.Policy
	// Identity is the disk as it was when the person confirmed it.
	Identity *engine.Identity
	// NoCryptexCache drops the kit's cryptex cache: an assembly nobody collects would only write the sealed images into
	// the kit.
	NoCryptexCache bool
	// Finish names the steps (FinishKinds) this Mac leaves to the target. Only for an image.
	Finish []string
}

// Render is the configuration for this kit assembling in r.Local (kit.py render).
func (k *Kit) Render(r Rendering) (*Config, error) {
	kit, local := trimDir(k.Dir), trimDir(r.Local)
	if local == kit || strings.HasPrefix(local, kit+"/") {
		return nil, fmt.Errorf("LOCAL %s is inside the kit %s; the kit is read-only to the assembly", local, kit)
	}
	config := mapStrings(k.config, false, func(s string) string {
		return strings.ReplaceAll(strings.ReplaceAll(s, localToken, local), kitToken, kit)
	}).(*object)
	if r.NoCryptexCache {
		config.del("cryptex_cache")
	}
	switch {
	case r.Disk != "":
		if r.ConfirmDisk == "" {
			return nil, errors.New("a disk target needs the disk's name again as its confirmation")
		}
		policy := r.Policy
		if policy == "" {
			policy = engine.Internal
		}
		if policy != engine.Internal && policy != engine.External {
			return nil, fmt.Errorf("disk policy %q: internal or external", policy)
		}
		config.set("disk", r.Disk).set("confirm_disk", r.ConfirmDisk).set("disk_policy", string(policy))
		if r.Identity != nil {
			config.set("disk_identity", identityJSON(*r.Identity))
		}
	case r.Identity != nil:
		return nil, errors.New("a disk identity needs a disk")
	default:
		config.set("image", local+"/target.img")
	}
	if len(r.Finish) > 0 {
		if r.Disk != "" {
			return nil, errors.New("finish steps are for an image file: an assembly onto a disk finishes there")
		}
		config.set("finish", toList(r.Finish))
	}
	rendered, err := newConfig(config)
	if err != nil {
		return nil, err
	}
	rendered.kitDir = k.Dir
	return rendered, nil
}

func trimDir(p string) string {
	if p = strings.TrimRight(p, "/"); p == "" {
		return "/"
	}
	return p
}

func toList(s []string) []any {
	a := make([]any, len(s))
	for i, x := range s {
		a[i] = x
	}
	return a
}

// identityJSON is tools/hao disks.identity()'s object.
func identityJSON(id engine.Identity) *object {
	parts := slices.Clone(id.Partitions)
	slices.Sort(parts)
	var bus any
	if id.Bus != "" {
		bus = id.Bus
	}
	return newObject().set("media", id.Media).set("size", id.Size).set("bus", bus).set("path", id.Path).set("partitions", toList(parts))
}

// ParseIdentity reads a disk identity as hao writes it for --disk-identity: exactly its five keys.
func ParseIdentity(data []byte) (*engine.Identity, error) {
	v, err := decodeJSON(data)
	o, _ := v.(*object)
	if err != nil || o == nil {
		return nil, errors.New("not a disk identity (bus, media, partitions, path, size)")
	}
	return identityOf(o)
}

func identityOf(o *object) (*engine.Identity, error) {
	keys := slices.Sorted(slices.Values(o.keys))
	if !slices.Equal(keys, []string{"bus", "media", "partitions", "path", "size"}) {
		return nil, errors.New("not a disk identity (bus, media, partitions, path, size)")
	}
	id := &engine.Identity{Media: o.str("media"), Bus: o.str("bus"), Path: o.str("path")}
	if n, ok := o.get("size").(json.Number); ok {
		id.Size, _ = n.Int64()
	} else if n, ok := o.get("size").(int64); ok {
		id.Size = n
	}
	for _, p := range o.list("partitions") {
		s, ok := p.(string)
		if !ok {
			return nil, errors.New("not a disk identity: a partition is no text")
		}
		id.Partitions = append(id.Partitions, s)
	}
	slices.Sort(id.Partitions)
	return id, nil
}

// Hook is a recipe of the set's oclp-hook stage. Script is its src/kc-hook.sh, empty when its files only come from the
// overlays.
type Hook struct {
	Name   string `json:"name"`
	Script string `json:"kc_hook"`
}

// Post is a recipe of the post stage, run after the snapshot with the System read-only.
type Post struct {
	Name   string `json:"name"`
	Script string `json:"script"`
	Folder string `json:"folder"`
}

// Hardware is OCLP's hardware overlay: the kit's program that applies it, and the overlay.
type Hardware struct {
	Tool     string `json:"tool"`
	Artifact string `json:"artifact"`
}

// Overlays is the overlay plan and the kit's program that installs a recipe's files from it.
type Overlays struct {
	Plan      string `json:"plan"`
	Files     string `json:"files"`
	Installer string `json:"installer"`
	Livepatch string `json:"livepatch"`
}

// Config is golden-image.py's configuration, rendered for one run. Its JSON is the same file.
type Config struct {
	kitDir string // the directory checked when building from ReadKit.Render
	raw    *object

	Work           string            `json:"work"`
	Image          string            `json:"image"`
	Disk           string            `json:"disk"`
	ConfirmDisk    string            `json:"confirm_disk"`
	DiskPolicy     string            `json:"disk_policy"`
	SizeBytes      int64             `json:"size_bytes"`
	Name           string            `json:"name"`
	Python         string            `json:"python"`
	LayoutHelper   string            `json:"layout_helper"`
	PristineScript string            `json:"pristine_script"`
	KDKPreparer    string            `json:"kdk_preparer"`
	Payload        string            `json:"payload"`
	Kernel         string            `json:"kernel"`
	KDK            string            `json:"kdk"`
	FL             string            `json:"fl"`
	DonorTool      string            `json:"donor_tool"`
	Donors         map[string]string `json:"donors"`
	ESP            string            `json:"esp"`
	Hardware       *Hardware         `json:"hardware"`
	Hooks          []Hook            `json:"hooks"`
	Posts          []Post            `json:"posts"`
	Environment    map[string]string `json:"environment"`
	Overlays       *Overlays         `json:"overlays"`
	CryptexCache   string            `json:"cryptex_cache"`
	CacheFamily    string            `json:"cache_family"`
	CacheHook      string            `json:"cache_rebuild_hook"`
	Declared       string            `json:"declared"`
	CopyInventory  string            `json:"copy_inventory"`
	CopySHA256     string            `json:"copy_image_sha256"`
	Finish         []string          `json:"finish"`

	Identity   *engine.Identity `json:"-"`
	donorOrder []string
}

// ParseConfig reads a rendered configuration (LOCAL/config.json), Python's or this program's.
func ParseConfig(data []byte) (*Config, error) {
	v, err := decodeJSON(data)
	o, _ := v.(*object)
	if err != nil || o == nil {
		return nil, errors.New("the configuration is not a JSON object")
	}
	return newConfig(o)
}

func newConfig(raw *object) (*Config, error) {
	c := &Config{raw: raw}
	if err := json.Unmarshal(dumps(raw, -1, false), c); err != nil {
		return nil, fmt.Errorf("the kit's configuration cannot be read: %w", err)
	}
	c.raw = raw
	if c.Work == "" || c.Name == "" {
		return nil, errors.New("the kit's configuration names no work folder or no volume name")
	}
	if id := raw.obj("disk_identity"); id != nil {
		var err error
		if c.Identity, err = identityOf(id); err != nil {
			return nil, err
		}
	}
	if d := raw.obj("donors"); d != nil {
		c.donorOrder = slices.Clone(d.keys)
	}
	return c, nil
}

// JSON is the configuration as kit.py writes LOCAL/config.json.
func (c *Config) JSON() []byte { return append(dumps(c.raw, 2, false), '\n') }

// with is the configuration with KEY set to VALUE.
func (c *Config) with(key string, value any) *Config {
	raw := clone(c.raw).(*object)
	raw.set(key, value)
	n, err := newConfig(raw)
	if err != nil {
		panic("a fault in hao: " + err.Error())
	}
	n.kitDir = c.kitDir
	return n
}

// WriteConfig writes the configuration to the new file PATH, never through a file or link that is there: root reads it.
func (c *Config) WriteConfig(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|unix.O_NOFOLLOW, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(c.JSON())
	return errors.Join(err, f.Close())
}

// sources are the folders and files the build reads or writes outside the target: none may be on a disk it erases.
func (c *Config) sources() []string {
	paths := []string{c.Work, c.Python, c.Payload, c.Kernel, c.KDK, c.FL, c.ESP, c.DonorTool}
	for _, k := range c.donorOrder {
		paths = append(paths, c.Donors[k])
	}
	if c.Hardware != nil {
		paths = append(paths, c.Hardware.Artifact)
	}
	var out []string
	for _, p := range paths {
		if p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

func readAll(f *os.File, limit int64) ([]byte, error) {
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > limit {
		return nil, fmt.Errorf("%s is no file of a size hao reads", f.Name())
	}
	data := make([]byte, st.Size())
	n, err := f.ReadAt(data, 0)
	if int64(n) == st.Size() {
		err = nil
	}
	return data[:n], err
}

// openNew makes the new file PATH, never through a file or link that is there.
func openNew(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|unix.O_NOFOLLOW, 0o644)
}

// openPlain opens the regular file NAME of ROOT for reading. A link is not followed, wherever it points: what was looked
// at and what was opened are the same file, or nothing is read.
func openPlain(root *os.Root, name string) (*os.File, error) {
	before, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is no plain file", name)
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	if after, err := f.Stat(); err != nil || !os.SameFile(before, after) {
		f.Close()
		return nil, fmt.Errorf("%s changed while it was opened", name)
	}
	return f, nil
}
