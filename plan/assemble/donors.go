package assemble

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sys/unix"
	"howett.net/plist"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/core/pyjson"
	"github.com/lythka/hao/core/work"
	diskimg "github.com/lythka/hao/disk/image"
	"github.com/lythka/hao/disk/vol"
	"github.com/lythka/hao/plan/jobs"
)

// The layers between the volumes and the recipes, and the ones after them: the Data template, the firmlinks, Tahoe's
// extensions and native roots, the Intel kexts of the KDK and the Darwin 27 kernel file (golden-pristine.sh finalize);
// Tahoe's Preboot and Recovery files and the OpenCore partition; OCLP's hardware overlay; the snapshot; the exported
// OpenCore partition. Donor folders are installed as release/host-tools/tahoe-donors/make install-* installs them.

func init() {
	layerFuncs["golden-finalize"] = (*assembler).finalize
	layerFuncs["boot-and-esp"] = (*assembler).bootstrap
	layerFuncs["hardware"] = (*assembler).hardware
	layerFuncs["snapshot"] = (*assembler).snapshot
	layerFuncs["efi-bundle"] = (*assembler).exportEFI
}

// fatCopy copies onto the FAT ESP with data only. A Recovery runs no doubleagentd, the daemon that stores a FAT volume's
// extended attributes and access lists, so ditto's defaults fail there with "Attribute not found".
var fatCopy = []string{"ditto", "--norsrc", "--noextattr", "--noacl"}

// kit runs a program or script of the kit with the recipes' environment.
func (a *assembler) kit(ctx context.Context, env map[string]string, argv ...string) error {
	if env == nil {
		env = a.environment
	}
	_, err := a.cmd.call(ctx, Call{Argv: argv, Env: env})
	return err
}

// auditEFI checks the EFI copy OUT as hao-opencore's step checks the partition, with the reasons in the recipe's folder.
func (a *assembler) auditEFI(ctx context.Context, out *os.Root, recipe string) error {
	reasons, err := os.OpenRoot(filepath.Join(recipe, "src"))
	if err != nil {
		return err
	}
	defer reasons.Close()
	_, targetData, err := readTargetInfo(a.environment)
	if err != nil {
		return err
	}
	_, err = producer.Default().Run(ctx, producer.OpOpenCoreAudit, producer.Request{
		Views: map[string]artifact.View{
			"esp":     artifact.WrapRoot("esp", out),
			"reasons": artifact.WrapRoot("reasons", reasons),
		},
		Settings: producer.OpenCoreAuditSettings{TargetData: targetData},
	})
	return err
}

// firmlink is one line of usr/share/firmlinks: a folder of the System that shows a folder of Data.
type firmlink struct{ source, target string }

// firmlinks reads the System's own list as golden-pristine.sh reads it, each line checked.
func firmlinks(system *os.Root) ([]firmlink, error) {
	f, err := vol.OpenPlain(system, "usr/share/firmlinks")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := vol.ReadAll(f, 1<<20)
	if err != nil {
		return nil, err
	}
	bad := func(s string, patterns ...string) bool {
		for _, p := range patterns {
			switch {
			case strings.HasPrefix(p, "*") && strings.HasSuffix(p, "*"):
				if strings.Contains(s, p[1:len(p)-1]) {
					return true
				}
			case strings.HasPrefix(p, "*"):
				if strings.HasSuffix(s, p[1:]) {
					return true
				}
			case strings.HasSuffix(p, "*"):
				if strings.HasPrefix(s, p[:len(p)-1]) {
					return true
				}
			case s == p:
				return true
			}
		}
		return false
	}
	var links []firmlink
	for line := range strings.SplitSeq(string(data), "\n") {
		source, target, _ := strings.Cut(strings.TrimLeft(line, "\t"), "\t")
		target = strings.Trim(target, "\t")
		if source == "" || strings.HasPrefix(source, "#") {
			continue
		}
		if !strings.HasPrefix(source, "/") {
			return nil, errors.New("firmlink source is not absolute: " + source)
		}
		if bad(source, "/", "*/../*", "*/..", "*/./*", "*/.", "*//*") {
			return nil, errors.New("invalid firmlink source: " + source)
		}
		if bad(target, "", "/*", "..", "../*", "*/../*", "*/..", "./*", "*/./*", "*/.", "*//*") {
			return nil, errors.New("invalid firmlink target: " + target)
		}
		links = append(links, firmlink{source, target})
	}
	return links, nil
}

// finalize fills Data from the System's template, sets the firmlinks (or lists them for the target), installs Tahoe's
// extensions, the Intel kexts of the KDK, the Darwin 27 kernel file and Tahoe's native roots.
func (a *assembler) finalize(ctx context.Context, rep *work.Report) error {
	c := a.config
	sys, data := a.mounts["system"], a.mounts["data"]
	for _, p := range []string{sys, data} {
		if real, err := filepath.EvalSymlinks(p); err != nil || real == "/" || real == "/System/Volumes/Data" {
			return errors.Join(err, errors.New("System and Data must be separate offline output roots"))
		}
	}
	if strings.HasPrefix(sys+"/", data+"/") || strings.HasPrefix(data+"/", sys+"/") {
		return errors.New("System/Data roots overlap")
	}
	if c.FL == "" || c.Kernel == "" || c.KDK == "" || c.Donors["extensions"] == "" {
		return errors.New("finalize input missing")
	}
	if err := a.cmd.run(ctx, "diskutil", "enableOwnership", data); err != nil {
		return err
	}
	if a.config.kitDir != "" {
		return a.finalizeKitScheduled(ctx, rep, sys)
	}
	rep.Item("Data template")
	if err := a.cmd.run(ctx, "ditto", "--rsrc", "--extattr", "--acl", filepath.Join(sys, "System/Library/Templates/Data"), data); err != nil {
		return err
	}
	system, err := a.root(ctx, "system")
	if err != nil {
		return err
	}
	dataRoot, err := a.root(ctx, "data")
	if err != nil {
		return err
	}
	rep.Item("firmlinks")
	links, err := firmlinks(system)
	if err != nil {
		return err
	}
	if err := a.prepareFirmlinks(ctx, system, dataRoot, links); err != nil {
		return err
	}
	rep.Item("Tahoe extensions")
	if err := a.installTahoeDonor(ctx, rep, c.Donors["extensions"], system, "extensions"); err != nil {
		return err
	}
	rep.Item("Intel kexts of the KDK")
	if err := a.intelKDK(ctx, sys); err != nil {
		return err
	}
	// The only install of the Darwin 27 x86_64 kernel file. It belongs to the base because the hardware overlay reads its
	// Darwin version; the recipe darwin27-kernel later links the collections around it.
	rep.Item("Darwin 27 kernel")
	if err := a.installKernel(ctx, rep, system); err != nil {
		return err
	}
	if native := c.Donors["native"]; native != "" {
		rep.Item("Tahoe native roots")
		if err := a.installTahoeDonor(ctx, rep, native, system, "system"); err != nil {
			return err
		}
	}
	return a.cmd.run(ctx, "sync")
}

func (a *assembler) installTahoeDonor(ctx context.Context, rep *work.Report, artifactDir string, targetRoot *os.Root, role string) error {
	if artifactDir == "" {
		return fmt.Errorf("the kit names no donor folder for %s", role)
	}
	artView, err := diskimg.OpenReadOnlyView("artifact", artifactDir)
	if err != nil {
		return err
	}
	defer artView.Close()
	res, err := producer.Default().Run(ctx, producer.OpTahoeInstall, producer.Request{
		Report:   rep,
		Views:    map[string]artifact.View{"artifact": artView},
		Settings: producer.TahoeInstallSettings{Role: role},
	})
	if err != nil {
		return err
	}
	plan, ok := res.Output.(*producer.TahoeInstallPlan)
	if !ok {
		return fmt.Errorf("donor.tahoe.install returned %T, want *TahoeInstallPlan", res.Output)
	}
	return diskimg.ApplyTahoePlan(ctx, rep, artView.Root(), targetRoot, plan)
}

// splitDataTemplateDirs expands only the heavy top-level Data template folders
// (System/Library/CoreServices ~322 MB, AssetsV2 ~310 MB, Library ~180 MB) so
// golden-finalize copies them across 4 workers instead of one 29 s single-threaded ditto.
var splitDataTemplateDirs = map[string]bool{
	"":               true,
	"System":         true,
	"System/Library": true,
	"Library":        true,
}

// symlinkPattern is one entry from System/Library/Templates/Data.symlink-patterns.
type symlinkPattern struct {
	raw       string   // original trimmed pattern line (for receipt AdditionalInformation)
	parts     []string // slash-split pattern segments (for dirGlob / fileGlob)
	prefix    string   // directory prefix (for treeFiles: "<prefix>/**")
	dirGlob   bool     // trailing "/": match directory and emit symlink with trailing "/"
	treeFiles bool     // trailing "/**": match every regular file strictly below prefix
}

func parseSymlinkPatterns(data []byte) []symlinkPattern {
	var out []symlinkPattern
	for raw := range strings.SplitSeq(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		switch {
		case strings.HasSuffix(line, "/**"):
			out = append(out, symlinkPattern{raw: line, prefix: strings.TrimSuffix(line, "/**"), treeFiles: true})
		case strings.HasSuffix(line, "/"):
			trimmed := strings.TrimSuffix(line, "/")
			out = append(out, symlinkPattern{raw: trimmed, parts: strings.Split(trimmed, "/"), dirGlob: true})
		default:
			out = append(out, symlinkPattern{raw: line, parts: strings.Split(line, "/")})
		}
	}
	return out
}

func matchSegGlob(rel string, pat []string) bool {
	parts := strings.Split(rel, "/")
	if len(parts) != len(pat) {
		return false
	}
	for i := range parts {
		ok, err := path.Match(pat[i], parts[i])
		if err != nil || !ok {
			return false
		}
	}
	return true
}

// matchSymlinkPattern reports whether REL (with ISDIR) matches one of Apple's Data.symlink-patterns,
// returning (matched, trailingSlash).
func matchSymlinkPattern(patterns []symlinkPattern, rel string, isDir bool) (bool, bool) {
	if rel == "" {
		return false, false
	}
	for _, p := range patterns {
		switch {
		case p.treeFiles:
			if !isDir && strings.HasPrefix(rel, p.prefix+"/") {
				return true, false
			}
		case p.dirGlob:
			if isDir && matchSegGlob(rel, p.parts) {
				return true, true
			}
		default:
			if !isDir && matchSegGlob(rel, p.parts) {
				return true, false
			}
		}
	}
	return false, false
}

// isSymlinkPatternAncestor reports whether directory REL could contain any match of PATTERNS
// and therefore must be traversed rather than handed whole to ditto.
func isSymlinkPatternAncestor(patterns []symlinkPattern, rel string) bool {
	if rel == "" {
		return len(patterns) > 0
	}
	parts := strings.Split(rel, "/")
	for _, p := range patterns {
		if p.treeFiles {
			if rel == p.prefix || strings.HasPrefix(p.prefix, rel+"/") || strings.HasPrefix(rel, p.prefix+"/") {
				return true
			}
			continue
		}
		if len(parts) < len(p.parts) {
			matched := true
			for i := range parts {
				if ok, err := path.Match(p.parts[i], parts[i]); err != nil || !ok {
					matched = false
					break
				}
			}
			if matched {
				return true
			}
		}
	}
	return false
}

// copyDataTemplate instantiates System/Library/Templates/Data into Data in parallel across 4 workers:
// honoring Apple's System/Library/Templates/Data.symlink-patterns (emitting relative symlinks into
// System/Library/Templates/Data instead of duplicating ~500 MB of read-only assets), restoring BSD
// flags and com.apple.rootless xattrs that ditto drops, restoring expanded folder metadata in
// post-order, and writing Apple's com.apple.files.data-template.{plist,bom} receipt pair.
// Falls back to a single ditto if the template directory is absent (synthetic tests).
func (a *assembler) copyDataTemplate(ctx context.Context, system *os.Root, srcTop, dstTop string, dst *os.Root) error {
	src, err := os.OpenRoot(srcTop)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return a.cmd.run(ctx, "ditto", "--rsrc", "--extattr", "--acl", srcTop, dstTop)
		}
		return err
	}
	defer src.Close()
	var patterns []symlinkPattern
	if raw, perr := os.ReadFile(filepath.Join(filepath.Dir(srcTop), "Data.symlink-patterns")); perr == nil {
		patterns = parseSymlinkPatterns(raw)
	}
	type copyItem struct {
		rel     string
		isDir   bool
		entries int
	}
	var items []copyItem
	var metaAfter []string
	symlinks := map[string]string{}
	dirSymlinks := map[string]bool{}
	var visit func(rel string) error
	visit = func(rel string) error {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		name := rel
		if name == "" {
			name = "."
		}
		info, err := src.Lstat(name)
		if err != nil {
			return err
		}
		isLink := info.Mode()&fs.ModeSymlink != 0
		if !isLink {
			if matched, trail := matchSymlinkPattern(patterns, rel, info.IsDir()); matched {
				depth := strings.Count(rel, "/")
				target := strings.Repeat("../", depth) + "System/Library/Templates/Data/" + rel
				if trail {
					target += "/"
					dirSymlinks[rel] = true
				}
				symlinks[rel] = target
				if err := dst.Symlink(target, name); err != nil {
					return err
				}
				return copyLinkMeta(src, dst, dstTop, rel)
			}
		}
		switch {
		case isLink:
			target, err := src.Readlink(name)
			if err != nil {
				return err
			}
			if err := dst.Symlink(target, name); err != nil {
				return err
			}
			return copyLinkMeta(src, dst, dstTop, rel)
		case info.IsDir() && (splitDataTemplateDirs[rel] || isSymlinkPatternAncestor(patterns, rel)):
			if rel != "" {
				if err := dst.MkdirAll(name, 0o755); err != nil {
					return err
				}
			}
			names, err := dirNames(src, name)
			if err != nil {
				return err
			}
			for _, child := range names {
				if err := visit(path.Join(rel, child)); err != nil {
					return err
				}
			}
			metaAfter = append(metaAfter, rel)
			return nil
		}
		n := 0
		if info.IsDir() {
			n = dirEntryCount(src, name)
		}
		items = append(items, copyItem{rel: rel, isDir: info.IsDir(), entries: n})
		return nil
	}
	if err := visit(""); err != nil {
		return err
	}
	slices.SortStableFunc(items, func(x, y copyItem) int {
		if x.isDir != y.isDir {
			if x.isDir {
				return -1
			}
			return 1
		}
		if y.entries != x.entries {
			if y.entries > x.entries {
				return 1
			}
			return -1
		}
		return strings.Compare(x.rel, y.rel)
	})
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(min(runtime.GOMAXPROCS(0), 4))
	for _, it := range items {
		g.Go(func() error {
			if err := a.cmd.run(gctx, "ditto", "--rsrc", "--extattr", "--acl", filepath.Join(srcTop, it.rel), filepath.Join(dstTop, it.rel)); err != nil {
				return err
			}
			_, err := restoreSetID(gctx, src, dst, it.rel)
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}
	for _, rel := range metaAfter {
		if err := a.copyMetadata(ctx, src, dst, srcTop, dstTop, rel, false); err != nil {
			return err
		}
	}
	if len(patterns) > 0 {
		if err := a.writeDataTemplateReceipt(ctx, system, srcTop, dst, patterns, symlinks, dirSymlinks); err != nil {
			return err
		}
	}
	return nil
}

const (
	receiptPlistRel = "Library/Apple/System/Library/Receipts/com.apple.files.data-template.plist"
	receiptBomRel   = "Library/Apple/System/Library/Receipts/com.apple.files.data-template.bom"
)

var posixCksumTable = func() [256]uint32 {
	var t [256]uint32
	for i := range t {
		c := uint32(i) << 24
		for range 8 {
			if c&0x80000000 != 0 {
				c = (c << 1) ^ 0x04c11db7
			} else {
				c <<= 1
			}
		}
		t[i] = c
	}
	return t
}()

// posixCksum computes the POSIX cksum(1) / lsbom(8) CRC-32 checksum of data.
func posixCksum(data []byte) uint32 {
	var c uint32
	for _, b := range data {
		c = (c << 8) ^ posixCksumTable[byte(c>>24)^b]
	}
	for n := len(data); n > 0; n >>= 8 {
		c = (c << 8) ^ posixCksumTable[byte(c>>24)^byte(n)]
	}
	return ^c
}

func underAnyDir(rel string, dirs map[string]bool) bool {
	for i := len(rel) - 1; i > 0; i-- {
		if rel[i] == '/' && dirs[rel[:i]] {
			return true
		}
	}
	return false
}

type dataTemplateAdditionalInfo struct {
	SymlinkedDirectoryPatterns []string `plist:"SymlinkedDirectoryPatterns"`
	SymlinkedFilePatterns      []string `plist:"SymlinkedFilePatterns"`
	SystemBuild                string   `plist:"SystemBuild"`
	SystemVersion              string   `plist:"SystemVersion"`
}

type dataTemplateReceipt struct {
	AdditionalInformation dataTemplateAdditionalInfo `plist:"AdditionalInformation"`
	InstallDate           time.Time                  `plist:"InstallDate"`
	InstallPrefixPath     string                     `plist:"InstallPrefixPath"`
	InstallProcessName    string                     `plist:"InstallProcessName"`
	PackageGroups         []string                   `plist:"PackageGroups"`
	PackageIdentifier     string                     `plist:"PackageIdentifier"`
	PackageVersion        string                     `plist:"PackageVersion"`
}

// writeDataTemplateReceipt writes Library/Apple/System/Library/Receipts/com.apple.files.data-template.plist
// matching Apple's templateMigrator schema and regenerates com.apple.files.data-template.bom via lsbom/mkbom
// so the receipt reflects the symlinked Data layout (omitting shadowed template children).
func (a *assembler) writeDataTemplateReceipt(ctx context.Context, system *os.Root, srcTop string, dst *os.Root, patterns []symlinkPattern, symlinks map[string]string, dirSymlinks map[string]bool) error {
	var sysBuild, sysVersion string
	if system != nil {
		if raw, err := system.ReadFile("System/Library/CoreServices/SystemVersion.plist"); err == nil {
			var sv struct {
				Build   string `plist:"ProductBuildVersion"`
				Version string `plist:"ProductVersion"`
			}
			if _, err := plist.Unmarshal(raw, &sv); err == nil {
				sysBuild, sysVersion = sv.Build, sv.Version
			}
		}
	}
	dirPats := []string{}
	filePats := []string{}
	for _, p := range patterns {
		if p.dirGlob {
			dirPats = append(dirPats, p.raw)
		} else {
			filePats = append(filePats, p.raw)
		}
	}
	now := time.Now().UTC()
	if a.build != nil && a.build.now != nil {
		now = a.build.now().UTC()
	}
	receipt := dataTemplateReceipt{
		AdditionalInformation: dataTemplateAdditionalInfo{
			SymlinkedDirectoryPatterns: dirPats,
			SymlinkedFilePatterns:      filePats,
			SystemBuild:                sysBuild,
			SystemVersion:              sysVersion,
		},
		InstallDate:        now,
		InstallPrefixPath:  "/",
		InstallProcessName: "templateMigrator",
		PackageGroups: []string{
			"com.apple.FindSystemFiles.pkg-group",
			"com.apple.OSTemplate.pkg-group",
		},
		PackageIdentifier: "com.apple.files.data-template",
		PackageVersion:    sysVersion,
	}
	plistBytes, err := plist.MarshalIndent(receipt, plist.XMLFormat, "\t")
	if err != nil {
		return err
	}
	if !bytes.HasSuffix(plistBytes, []byte("\n")) {
		plistBytes = append(plistBytes, '\n')
	}
	if err := writeReceiptFile(ctx, dst, receiptPlistRel, plistBytes); err != nil {
		return err
	}

	srcBom := filepath.Join(srcTop, receiptBomRel)
	if _, err := os.Stat(srcBom); err != nil {
		return nil
	}
	if _, err := os.Stat("/usr/bin/lsbom"); err != nil {
		return nil
	}
	if _, err := os.Stat("/usr/bin/mkbom"); err != nil {
		return nil
	}
	rawBom, err := a.cmd.read(ctx, "lsbom", srcBom)
	if err != nil {
		return err
	}
	var filtered strings.Builder
	filtered.Grow(len(rawBom))
	for line := range strings.SplitSeq(string(rawBom), "\n") {
		if line == "" {
			continue
		}
		entryPath, _, _ := strings.Cut(line, "\t")
		rel := strings.TrimPrefix(entryPath, "./")
		if rel != "." && underAnyDir(rel, dirSymlinks) {
			continue
		}
		if target, ok := symlinks[rel]; ok {
			fmt.Fprintf(&filtered, "./%s\t120755\t0/0\t%d\t%d\t%s\n", rel, len(target), posixCksum([]byte(target)), target)
			continue
		}
		filtered.WriteString(line)
		filtered.WriteByte('\n')
	}
	tmpDir, err := os.MkdirTemp(a.work, "data-template-receipt-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)
	listPath := filepath.Join(tmpDir, "filelist.txt")
	if err := os.WriteFile(listPath, []byte(filtered.String()), 0o600); err != nil {
		return err
	}
	bomPath := filepath.Join(tmpDir, "data-template.bom")
	if err := a.cmd.run(ctx, "mkbom", "-i", listPath, bomPath); err != nil {
		return err
	}
	bomBytes, err := os.ReadFile(bomPath)
	if err != nil {
		return err
	}
	return writeReceiptFile(ctx, dst, receiptBomRel, bomBytes)
}

func writeReceiptFile(ctx context.Context, dst *os.Root, rel string, data []byte) error {
	if err := dst.MkdirAll(path.Dir(rel), 0o755); err != nil {
		return err
	}
	if _, err := dst.Lstat(rel); err == nil {
		if err := vol.Unlock(dst, rel); err != nil {
			return err
		}
		if err := dst.Remove(rel); err != nil {
			return err
		}
	}
	if _, _, err := work.NewFile(ctx, dst, rel, 0o644, bytes.NewReader(data), nil); err != nil {
		return err
	}
	n, err := vol.At(dst, rel)
	if err != nil {
		return err
	}
	defer n.Close()
	if err := n.Chmod(0o644); err != nil {
		return err
	}
	return asRoot(func() error {
		if err := n.Chown(0, 0); err != nil {
			return err
		}
		return n.Chflags(vol.SFRestricted)
	})
}

func (a *assembler) installData(ctx context.Context, rep *work.Report, system, dataRoot *os.Root, links []firmlink) error {
	rep.Item("Data template")
	if err := a.copyDataTemplate(ctx, system, filepath.Join(a.mounts["system"], "System/Library/Templates/Data"), a.mounts["data"], dataRoot); err != nil {
		return err
	}
	rep.Item("firmlinks")
	return a.prepareFirmlinks(ctx, system, dataRoot, links)
}

func (a *assembler) prepareFirmlinks(ctx context.Context, system, dataRoot *os.Root, links []firmlink) error {
	later := slices.Contains(a.finish, "firmlinks")
	listed := ""
	for _, l := range links {
		// Apple's list has anchors a System may not have (AppleInternal)
		if _, err := system.Lstat(l.source[1:]); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if st, err := dataRoot.Stat(l.target); err != nil || !st.IsDir() {
			if err := dataRoot.MkdirAll(l.target, 0o755); err != nil {
				return err
			}
			if err := dataRoot.Chmod(l.target, 0o755); err != nil {
				return err
			}
		}
		if later {
			listed += l.source + "\t" + l.target + "\n"
		} else if err := a.kit(ctx, nil, a.config.FL, "set", a.mounts["system"]+l.source, l.target); err != nil {
			return err
		}
	}
	if later { // checked and not set: the target's finish sets them
		if err := os.WriteFile(filepath.Join(a.work, firmlinksFile), []byte(listed), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// finalizeKitScheduled runs golden-finalize for Go-native kit builds via work.Schedule, overlapping
// Data template + firmlinks, Tahoe extensions, Intel KDK preparation, and kernel install cleanly.
func (a *assembler) finalizeKitScheduled(ctx context.Context, rep *work.Report, sys string) (err error) {
	c := a.config
	system, err := a.root(ctx, "system")
	if err != nil {
		return err
	}
	dataRoot, err := a.root(ctx, "data")
	if err != nil {
		return err
	}
	// Validate firmlinks before modifying any volume (same safety gate as serial finalize).
	links, err := firmlinks(system)
	if err != nil {
		return err
	}
	scratch := filepath.Join(a.work, "kdk")
	if err := os.Mkdir(scratch, 0o755); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(scratch)) }()
	kdkOut := filepath.Join(scratch, "kdk-intel")

	tasks := []jobs.Task{
		{
			ID: "finalize:data", Outputs: []string{"vol:data", "path:system/firmlinks"}, CPU: 2, Disk: jobs.DiskHigh, Weight: 14.0,
			MountState: jobs.MountSystemRW,
			Run: func(ctx context.Context, _ jobs.Budget) error {
				return a.installData(ctx, rep, system, dataRoot, links)
			},
		},
		{
			ID: "finalize:extensions", Outputs: []string{"path:system/extensions"}, CPU: 2, Disk: jobs.DiskMed, Weight: 6.0,
			MountState: jobs.MountSystemRW,
			Run: func(ctx context.Context, _ jobs.Budget) error {
				rep.Item("Tahoe extensions")
				return a.installTahoeDonor(ctx, rep, c.Donors["extensions"], system, "extensions")
			},
		},
		{
			ID: "finalize:kdk-prep", Outputs: []string{"artifact:kdk-intel"}, CPU: 4, Disk: jobs.DiskMed, Weight: 10.0,
			MountState: jobs.MountSystemRW,
			Run: func(ctx context.Context, _ jobs.Budget) error {
				rep.Item("Intel kexts of the KDK")
				kdkView, err := diskimg.OpenReadOnlyView("kdk", filepath.Join(c.KDK, "System/Library/Extensions"))
				if err != nil {
					return err
				}
				defer kdkView.Close()
				res, err := producer.Default().Run(ctx, producer.OpHardwareIntelKDK, producer.Request{
					Views:    map[string]artifact.View{"kdk": kdkView},
					StageDir: kdkOut,
				})
				if err != nil {
					return err
				}
				said, _ := json.MarshalIndent(res.Output, "", "  ")
				a.cmd.say(string(said))
				return a.cmd.run(ctx, "chown", "-R", "root:wheel", kdkOut)
			},
		},
		{
			ID: "finalize:kernel", Outputs: []string{"path:system/kernel"}, CPU: 1, Disk: jobs.DiskLow, Weight: 1.0,
			MountState: jobs.MountSystemRW,
			Run: func(ctx context.Context, _ jobs.Budget) error {
				rep.Item("Darwin 27 kernel")
				return a.installKernel(ctx, rep, system)
			},
		},
		{
			ID: "finalize:kdk-ditto", Inputs: []string{"artifact:kdk-intel"}, Outputs: []string{"path:system/extensions"},
			After: []jobs.PolicyEdge{
				{After: "finalize:extensions", Reason: "KDK Intel kexts merge over Tahoe extensions"},
				{After: "finalize:data", Reason: "avoid APFS container write contention on target.img"},
			},
			CPU: 2, Disk: jobs.DiskMed, Weight: 3.0, MountState: jobs.MountSystemRW,
			Run: func(ctx context.Context, _ jobs.Budget) error {
				return a.cmd.run(ctx, "ditto", "--rsrc", "--extattr", "--acl", kdkOut, filepath.Join(sys, "System/Library/Extensions"))
			},
		},
	}
	if native := c.Donors["native"]; native != "" {
		tasks = append(tasks, jobs.Task{
			ID:      "finalize:native",
			Outputs: []string{"path:system/native"},
			After: []jobs.PolicyEdge{
				{After: "finalize:kdk-ditto", Reason: "native roots replace extensions' folders of the same name"},
				{After: "finalize:kernel", Reason: "native roots sit alongside the installed kernel"},
			},
			CPU: 2, Disk: jobs.DiskMed, Weight: 4.0, MountState: jobs.MountSystemRW,
			Run: func(ctx context.Context, _ jobs.Budget) error {
				rep.Item("Tahoe native roots")
				return a.installTahoeDonor(ctx, rep, native, system, "system")
			},
		})
	}
	if err := jobs.Schedule(ctx, tasks, jobs.Pool{CPU: max(4, runtime.GOMAXPROCS(0)), DiskIO: 4}); err != nil {
		return err
	}
	return a.cmd.run(ctx, "sync")
}

func (a *assembler) intelKDK(ctx context.Context, sys string) (err error) {
	c := a.config
	scratch := filepath.Join(a.work, "kdk")
	if err := os.Mkdir(scratch, 0o755); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(scratch)) }()
	out := filepath.Join(scratch, "kdk-intel")
	kdkView, err := diskimg.OpenReadOnlyView("kdk", filepath.Join(c.KDK, "System/Library/Extensions"))
	if err != nil {
		return err
	}
	defer kdkView.Close()
	res, err := producer.Default().Run(ctx, producer.OpHardwareIntelKDK, producer.Request{
		Views:    map[string]artifact.View{"kdk": kdkView},
		StageDir: out,
	})
	if err != nil {
		return err
	}
	said, _ := json.MarshalIndent(res.Output, "", "  ")
	a.cmd.say(string(said))
	// only the new local copy gets its owner; the kit is never changed
	if err := a.cmd.run(ctx, "chown", "-R", "root:wheel", out); err != nil {
		return err
	}
	// ditto merges: existing files replaced, nothing deleted; as root it keeps owners, modes and attributes
	return a.cmd.run(ctx, "ditto", "--rsrc", "--extattr", "--acl", out, filepath.Join(sys, "System/Library/Extensions"))
}

const kernelPath = "System/Library/Kernels/kernel"

// installKernel puts the kit's kernel file at System/Library/Kernels/kernel as a new file, root:wheel 0644.
func (a *assembler) installKernel(ctx context.Context, rep *work.Report, system *os.Root) error {
	if err := system.MkdirAll(path.Dir(kernelPath), 0o755); err != nil {
		return err
	}
	if _, err := system.Lstat(kernelPath); err == nil {
		if err := vol.Unlock(system, kernelPath); err != nil {
			return err
		}
		if err := system.Remove(kernelPath); err != nil {
			return err
		}
	}
	// the kit's file itself: a link in its place is not followed
	src, err := os.OpenFile(a.config.Kernel, os.O_RDONLY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer src.Close()
	if _, _, err := work.NewFile(ctx, system, kernelPath, 0o644, src, rep.Add); err != nil {
		return err
	}
	n, err := vol.At(system, kernelPath)
	if err != nil {
		return err
	}
	defer n.Close()
	if err := asRoot(func() error { return n.Chown(0, 0) }); err != nil {
		return err
	}
	return n.Chmod(0o644)
}

// asRoot does what only root can do. Every real build is root's; an ordinary account's test leaves owners as they are.
func asRoot(fn func() error) error {
	if os.Geteuid() != 0 {
		return nil
	}
	return fn()
}

// bootstrap installs Tahoe's Intel Preboot and Recovery files into the group's folders, and copies the generated OpenCore
// partition, scheduling all three disjoint volumes concurrently via work.Schedule.
func (a *assembler) bootstrap(ctx context.Context, rep *work.Report) error {
	roleKey := map[string]string{"preboot": "boot", "recovery": "recovery"}
	type roleTarget struct {
		role     string
		artifact string
		folder   *os.Root
	}
	var roles []roleTarget
	for _, role := range []string{"preboot", "recovery"} {
		artifact := a.config.Donors[roleKey[role]]
		if artifact == "" {
			return fmt.Errorf("the kit names no donor folder for %s", role)
		}
		volume, err := a.root(ctx, role)
		if err != nil {
			return err
		}
		if _, err := volume.Lstat(a.group); err == nil { // a resumed run: what the failed attempt wrote goes first
			if err := a.cmd.run(ctx, "rm", "-rf", filepath.Join(a.mounts[role], a.group)); err != nil {
				return err
			}
		}
		if err := volume.Mkdir(a.group, 0o755); err != nil {
			return err
		}
		folder, err := volume.OpenRoot(a.group)
		if err != nil {
			return err
		}
		roles = append(roles, roleTarget{role: role, artifact: artifact, folder: folder})
	}
	defer func() {
		for _, rt := range roles {
			rt.folder.Close()
		}
	}()

	tasks := make([]jobs.Task, 0, len(roles)+1)
	for _, rt := range roles {
		r := rt
		tasks = append(tasks, jobs.Task{
			ID: work.StepID("boot:" + r.role), Outputs: []string{"vol:" + r.role}, CPU: 2, Disk: jobs.DiskMed, Weight: 2.0,
			Run: func(ctx context.Context, _ jobs.Budget) error {
				rep.Item("Tahoe " + r.role + " files")
				return a.installTahoeDonor(ctx, rep, r.artifact, r.folder, r.role)
			},
		})
	}
	tasks = append(tasks, jobs.Task{
		ID: "boot:esp", Outputs: []string{"vol:esp"}, CPU: 2, Disk: jobs.DiskMed, Weight: 2.5,
		Run: func(ctx context.Context, _ jobs.Budget) error {
			rep.Item("OpenCore")
			if err := a.cmd.run(ctx, append(slices.Clone(fatCopy), a.config.ESP, a.mounts["esp"])...); err != nil {
				return err
			}
			esp, err := a.root(ctx, "esp")
			if err != nil {
				return err
			}
			res, err := producer.Default().Run(ctx, producer.OpOpenCoreDropAppleDbl, producer.Request{
				Views: map[string]artifact.View{"esp": artifact.WrapRoot("esp", esp)},
			})
			if err != nil {
				return err
			}
			return diskimg.ApplyDelta(ctx, "", esp.Name(), res.Delta, nil, "efi.opencore.drop_appledouble")
		},
	})
	return jobs.Schedule(ctx, tasks, jobs.Pool{CPU: max(4, runtime.GOMAXPROCS(0)), DiskIO: 4})
}

var baseVolumes = []string{"system", "data", "preboot", "recovery"}

// hardware applies OCLP's legacy hardware overlay (work/step/hardware), or says that the target selects none.
func (a *assembler) hardware(ctx context.Context, rep *work.Report) error {
	c := a.config
	report := filepath.Join(a.work, "hardware.json")
	if c.Hardware == nil {
		text := pyjson.Dumps(pyjson.New().Set("overlay", nil).Set("why", "the target selects no OCLP patch sets"), 2, false)
		if err := os.WriteFile(report, append(text, '\n'), 0o644); err != nil {
			return err
		}
		a.cmd.say("hardware: no OCLP hardware overlay (the target selects no patch sets)")
	} else {
		system, err := a.root(ctx, "system")
		if err != nil {
			return err
		}
		data, err := a.root(ctx, "data")
		if err != nil {
			return err
		}
		uid, gid := 0, 0
		if os.Geteuid() != 0 { // an ordinary account's test, as asRoot
			uid, gid = os.Getuid(), os.Getgid()
		}
		artView, err := diskimg.OpenReadOnlyView("artifact", c.Hardware.Artifact)
		if err != nil {
			return err
		}
		defer artView.Close()
		stageDir, err := os.MkdirTemp(a.work, "hardware-stage-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(stageDir)
		res, err := producer.Default().Run(ctx, producer.OpHardwareApply, producer.Request{
			Report: rep,
			Views: map[string]artifact.View{
				"artifact": artView,
				"system":   artifact.WrapRoot("system", system),
				"data":     artifact.WrapRoot("data", data),
			},
			StageDir: stageDir,
			Settings: producer.HardwareApplySettings{Now: a.build.now()},
		})
		if err != nil {
			return err
		}
		plan, ok := res.Output.(*producer.HardwareApplyPlan)
		if !ok {
			return fmt.Errorf("hardware.apply returned %T, want *HardwareApplyPlan", res.Output)
		}
		if err := diskimg.ApplyHardwarePlan(ctx, rep, artView.Root(), stageDir, system, data, uid, gid, plan); err != nil {
			return err
		}
		if len(plan.Body) > 0 {
			f, err := os.OpenFile(report, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
			if err != nil {
				return err
			}
			_, werr := f.Write(plan.Body)
			if err := errors.Join(werr, f.Close()); err != nil {
				return err
			}
			a.cmd.say(strings.TrimSuffix(string(plan.Body), "\n"))
		}
	}
	return a.fixOwners(ctx, "base layers", baseVolumes)
}

// unknownID is the uid and gid of _unknown: a file read from a volume mounted without owners (the installer drive in the
// Recovery) has them, and ditto keeps them. No file of a macOS system belongs to them.
const unknownID = 99

// ownerOf reads a node's owner; a test puts another one here.
var ownerOf = func(st unix.Stat_t) (uid, gid uint32) { return st.Uid, st.Gid }

// fixedOwners gives root every uid and wheel every gid that is _unknown under ROOT, on its own device, links themselves,
// with CHOWN. It returns how many entries changed. 2639 Tahoe kexts were 99:99 once, and kmutil refused them all.
// Each directory is opened once via openat(O_DIRECTORY|O_NOFOLLOW) and walked across a bounded worker pool, avoiding
// repeated path-component traversals on the 500k-entry System volume.
func fixedOwners(ctx context.Context, root *os.Root, chown func(n vol.Node, uid, gid int) error) (int, error) {
	top, err := root.Open(".")
	if err != nil {
		return 0, err
	}
	var topSt unix.Stat_t
	topNode := vol.Node{Dir: top, Leaf: "."}
	if topSt, err = topNode.Lstat(); err != nil {
		top.Close()
		return 0, err
	}
	device := topSt.Dev
	var changed atomic.Int64
	var chownMu sync.Mutex
	maybeChown := func(n vol.Node, st unix.Stat_t) error {
		uid, gid := ownerOf(st)
		if uid != unknownID && gid != unknownID {
			return nil
		}
		u, g := -1, -1
		if uid == unknownID {
			u = 0
		}
		if gid == unknownID {
			g = 0
		}
		chownMu.Lock()
		err := chown(n, u, g)
		chownMu.Unlock()
		if err != nil {
			return err
		}
		changed.Add(1)
		return nil
	}
	if err := maybeChown(topNode, topSt); err != nil {
		top.Close()
		return 0, err
	}

	walkCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var firstErr error
	var errOnce sync.Once
	fail := func(err error) {
		if err == nil {
			return
		}
		errOnce.Do(func() {
			firstErr = err
			cancel(err)
		})
	}

	workers := min(runtime.GOMAXPROCS(0), 8)
	sem := make(chan struct{}, max(workers-1, 0))
	var wg sync.WaitGroup

	var walk func(dir *os.File) error
	walk = func(dir *os.File) error {
		defer dir.Close()
		if err := context.Cause(walkCtx); err != nil {
			return err
		}
		names, err := dir.Readdirnames(-1)
		if err != nil {
			return err
		}
		var subdirs []string
		for _, leaf := range names {
			if err := context.Cause(walkCtx); err != nil {
				return err
			}
			n := vol.Node{Dir: dir, Leaf: leaf}
			st, err := n.Lstat()
			if err != nil {
				return err
			}
			if err := maybeChown(n, st); err != nil {
				return err
			}
			if st.Mode&unix.S_IFMT == unix.S_IFDIR && st.Dev == device {
				subdirs = append(subdirs, leaf)
			}
		}
		dirFd := int(dir.Fd())
		for _, sub := range subdirs {
			if err := context.Cause(walkCtx); err != nil {
				return err
			}
			fd, err := unix.Openat(dirFd, sub, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
			if err != nil {
				return &os.PathError{Op: "openat", Path: sub, Err: err}
			}
			child := os.NewFile(uintptr(fd), sub)
			select {
			case sem <- struct{}{}:
				wg.Add(1)
				go func(f *os.File) {
					defer wg.Done()
					defer func() { <-sem }()
					if err := walk(f); err != nil {
						fail(err)
					}
				}(child)
			default:
				if err := walk(child); err != nil {
					return err
				}
			}
		}
		return nil
	}

	if err := walk(top); err != nil {
		fail(err)
	}
	wg.Wait()
	if firstErr != nil {
		return int(changed.Load()), firstErr
	}
	return int(changed.Load()), context.Cause(ctx)
}

func (a *assembler) fixOwners(ctx context.Context, when string, keys []string) error {
	var mounted []string
	var roots []*os.Root
	for _, key := range keys {
		if !slices.Contains(a.mounted, key) {
			continue
		}
		root, err := a.root(ctx, key)
		if err != nil {
			return err
		}
		mounted = append(mounted, key)
		roots = append(roots, root)
	}
	found := make([]int, len(mounted))
	g, gctx := errgroup.WithContext(ctx)
	for i, root := range roots {
		g.Go(func() error {
			n, err := fixedOwners(gctx, root, vol.Node.Chown)
			if err != nil {
				return err
			}
			found[i] = n
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}
	counts := pyjson.New()
	var said []string
	for i, key := range mounted {
		n := found[i]
		counts.Set(key, n)
		if n > 0 {
			said = append(said, fmt.Sprintf("%s %d", key, n))
		}
	}
	if _, ok := a.owners[when]; !ok {
		a.ownersOrder = append(a.ownersOrder, when)
	}
	a.owners[when] = counts
	if len(said) > 0 {
		a.cmd.say(when + ": _unknown (99) owners set to root:wheel: " + strings.Join(said, ", "))
	}
	return nil
}

// snapshotCommand is the bless that snapshots SYSTEM and makes the snapshot the boot root. Intel bless (a Recovery on the
// target) refuses --create-snapshot without --bootefi, so it takes OCLP's form, which also finds the Preboot volume
// itself; Apple silicon keeps --mount.
func snapshotCommand(system, machine string) []string {
	if machine == "x86_64" {
		return []string{"bless", "--folder", filepath.Join(system, "System/Library/CoreServices"), "--bootefi", "--create-snapshot"}
	}
	return []string{"bless", "--mount", system, "--create-snapshot"}
}

const coreServices = "System/Library/CoreServices"

// snapshot checks the set-ID files, updates Preboot, blesses the System and takes the boot snapshot, or leaves the
// snapshot to the target's finish.
func (a *assembler) snapshot(ctx context.Context, _ *work.Report) error {
	if err := a.fixOwners(ctx, "recipes", baseVolumes); err != nil {
		return err
	}
	sys := a.mounts["system"]
	system, err := a.root(ctx, "system")
	if err != nil {
		return err
	}
	// before the seal: a System that lost a set-ID mode is never snapshotted, and without its record nothing is sealed
	data, err := os.ReadFile(filepath.Join(a.work, "set-id.json"))
	if err != nil {
		return errors.New("missing System set-ID record; refusing to seal")
	}
	expected, err := parseSetID(data)
	if err != nil {
		return err
	}
	if bad := checkSetID(expected, system); len(bad) > 0 {
		return fmt.Errorf("%d set-user-ID/set-group-ID files differ from the macOS 27 System (diag#0057), not sealed: %s",
			len(bad), strings.Join(bad[:min(8, len(bad))], "; "))
	}
	a.cmd.say(fmt.Sprintf("%d set-ID files keep their mode and owner", len(expected)))
	if err := a.cmd.run(ctx, "rm", "-rf", filepath.Join(sys, ".Spotlight-V100")); err != nil {
		return err
	}
	if err := a.cmd.run(ctx, "diskutil", "apfs", "updatePreboot", a.devices["system"]); err != nil {
		return err
	}
	if err := a.refreshMount(ctx, "preboot"); err != nil {
		return err
	}
	preboot, err := a.root(ctx, "preboot")
	if err != nil {
		return err
	}
	version := filepath.Join(sys, coreServices, "SystemVersion.plist")
	for _, rel := range []string{coreServices + "/SystemVersion.plist", "boot/" + coreServices + "/SystemVersion.plist", "cryptex1/current/SystemVersion.plist"} {
		if err := preboot.MkdirAll(path.Join(a.group, path.Dir(rel)), 0o755); err != nil {
			return err
		}
		if err := a.cmd.run(ctx, "ditto", version, filepath.Join(a.mounts["preboot"], a.group, rel)); err != nil {
			return err
		}
	}
	if err := a.cmd.run(ctx, "bless", "--folder", filepath.Join(sys, coreServices), "--bootefi", "--label", a.config.Name); err != nil {
		return err
	}
	for _, name := range []string{".disk_label", ".disk_label_2x"} {
		if err := system.Remove(path.Join(coreServices, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	// Release this process's handle on System before bless --create-snapshot and posts' read-only remount.
	a.rootMu.Lock()
	if r := a.roots["system"]; r != nil {
		r.Close()
		delete(a.roots, "system")
	}
	a.rootMu.Unlock()
	for name, value := range map[string]string{".root_uuid": a.group, ".disk_label.contentDetails": a.config.Name} {
		at := path.Join(a.group, coreServices, name)
		if err := preboot.WriteFile(at, []byte(value), 0o644); err != nil {
			return err
		}
		if err := preboot.Chmod(at, 0o644); err != nil {
			return err
		}
	}
	if err := a.unmountVolume(ctx, "preboot", a.mounts["preboot"]); err != nil {
		return err
	}
	if slices.Contains(a.finish, "snapshot") {
		// the target's finish takes it, after the changes to the System it makes
		a.cmd.say("the boot snapshot is left to the target's finish")
	} else if err := a.cmd.run(ctx, snapshotCommand(sys, a.build.machine)...); err != nil {
		return err
	}
	state, err := a.snapshotState(ctx)
	if err != nil {
		return err
	}
	a.snapshotRecord = state
	return nil
}

// readPlist reads a property list, XML or binary, as a dictionary.
func readPlist(data []byte) (map[string]any, error) {
	var v map[string]any
	if _, err := plist.Unmarshal(data, &v); err != nil {
		return nil, err
	}
	return v, nil
}

func rootFile(root *os.Root, name string, limit int64) ([]byte, error) {
	f, err := vol.OpenPlain(root, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return vol.ReadAll(f, limit)
}

// exportEFI delivers the final OpenCore partition beside the image, with a manifest, for installation after the image is
// restored.
func (a *assembler) exportEFI(ctx context.Context, rep *work.Report) error {
	destination := filepath.Join(a.work, "boot-efi")
	if err := os.Mkdir(destination, 0o755); err != nil {
		return err
	}
	payload := filepath.Join(destination, "payload")
	if err := a.cmd.run(ctx, append(slices.Clone(fatCopy), a.mounts["esp"], payload)...); err != nil {
		return err
	}
	out, err := os.OpenRoot(payload)
	if err != nil {
		return err
	}
	defer out.Close()
	res, err := producer.Default().Run(ctx, producer.OpOpenCoreDropAppleDbl, producer.Request{
		Views: map[string]artifact.View{"esp": artifact.WrapRoot("esp", out)},
	})
	if err != nil {
		return err
	}
	if err := diskimg.ApplyDelta(ctx, "", payload, res.Delta, nil, "efi.opencore.drop_appledouble"); err != nil {
		return err
	}
	// Every OpenCore setting needs a recorded reason, on the partition as the last post left it.
	repaired := false
	for _, post := range a.config.Posts {
		if op, ok := producer.Default().PostOp(post.Name); ok && op == producer.OpOpenCoreBindRepairs {
			repaired = true
			if err := a.auditEFI(ctx, out, post.Folder); err != nil {
				return err
			}
		}
	}
	data, err := rootFile(out, "EFI/OC/config.plist", 64<<20)
	if err != nil {
		return err
	}
	config, err := readPlist(data)
	if err != nil {
		return fmt.Errorf("the OpenCore configuration cannot be read: %w", err)
	}
	system, err := a.root(ctx, "system")
	if err != nil {
		return err
	}
	if data, err = rootFile(system, coreServices+"/SystemVersion.plist", 1<<20); err != nil {
		return err
	}
	version, err := readPlist(data)
	if err != nil {
		return fmt.Errorf("SystemVersion.plist cannot be read: %w", err)
	}
	collection, err := work.HashFile(ctx, system, "System/Library/KernelCollections/BootKernelExtensions.kc", rep.Add)
	if err != nil {
		return err
	}
	files := pyjson.New()
	err = fs.WalkDir(out.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return errors.New("unexpected symlink in FAT EFI payload: " + filepath.Join(payload, name))
		}
		if d.Type().IsRegular() {
			sum, err := work.HashFile(ctx, out, name, rep.Add)
			files.Set(name, sum)
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	// some upstream configurations embed binary hardware probes: only what JSON can say goes into the manifest
	revision, model := pyjson.New(), any(nil)
	if r, ok := config["#Revision"].(map[string]any); ok {
		for _, k := range slices.Sorted(maps.Keys(r)) {
			switch v := r[k].(type) {
			case string, bool:
				revision.Set(k, v)
			case int64:
				revision.Set(k, v)
			case uint64:
				revision.Set(k, int64(v))
			}
		}
		if m, ok := r["Original-Model"].(string); ok {
			model = m
		}
	}
	manifest := pyjson.New().Set("schema", 1).Set("kind", "hao-prepared-efi").Set("os_build", version["ProductBuildVersion"]).
		Set("model", model).Set("kernel_collection_sha256", collection).Set("opencore_revision", revision).
		Set("kernel_repairs_applied", repaired).Set("files", files).
		Set("installation", "Install this complete payload after restoring its matching OS image. Do not regenerate a stock OCLP EFI over it.")
	return os.WriteFile(filepath.Join(destination, "manifest.json"), append(pyjson.Dumps(manifest, 2, false), '\n'), 0o644)
}

// holeMap is the holes of F as [start, end) pairs; none when the file system cannot report them.
func holeMap(f *os.File) [][2]int64 {
	st, err := f.Stat()
	if err != nil {
		return nil
	}
	size := st.Size()
	var holes [][2]int64
	for at := int64(0); at < size; {
		start, err := unix.Seek(int(f.Fd()), at, unix.SEEK_HOLE)
		if err != nil {
			return nil
		}
		if start >= size {
			break
		}
		end, err := unix.Seek(int(f.Fd()), start, unix.SEEK_DATA)
		if errors.Is(err, unix.ENXIO) { // only a hole is left
			end = size
		} else if err != nil {
			return nil
		}
		if end <= start {
			return nil
		}
		holes = append(holes, [2]int64{start, end})
		at = end
	}
	return holes
}

var cryptexImages = []string{"os.dmg", "app.dmg"}

// allocateCryptexImages leaves Preboot's cryptex images (CURRENT of ROOT, which is at PATH) with no holes, after the last
// recipe that writes them. The boot grafts them, and the APFS graft cannot map a hole, although a hole reads as zeros: so
// contents and seal are unchanged. Zeros go over every hole, os.clone.dmg is cloned again from a filled os.dmg, and it
// refuses before writing when the volume has less free space than the holes, or when a hole is left. FREE below 0: the
// volume is asked. It returns the bytes filled, by name.
func (a *assembler) allocateCryptexImages(ctx context.Context, root *os.Root, current, at string, free int64) (*pyjson.Object, error) {
	open := func(name string, flag int) *os.File {
		info, err := root.Lstat(path.Join(current, name))
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		f, err := root.OpenFile(path.Join(current, name), flag, 0)
		if err != nil {
			return nil
		}
		return f
	}
	holes := map[string][][2]int64{}
	var need int64
	var names []string
	for _, name := range cryptexImages {
		if f := open(name, os.O_RDONLY); f != nil {
			holes[name] = holeMap(f)
			f.Close()
			names = append(names, name)
			for _, h := range holes[name] {
				need += h[1] - h[0]
			}
		}
	}
	reclone := false
	if f := open("os.clone.dmg", os.O_RDONLY); f != nil {
		reclone = len(holes["os.dmg"]) > 0 || len(holeMap(f)) > 0
		f.Close()
	}
	if need > 0 {
		if free < 0 {
			dir, err := root.Open(current)
			if err != nil {
				return nil, err
			}
			var fs unix.Statfs_t
			err = unix.Fstatfs(int(dir.Fd()), &fs)
			dir.Close()
			if err != nil {
				return nil, err
			}
			free = int64(fs.Bavail) * int64(fs.Bsize)
		}
		if free < need+1<<30 {
			return nil, fmt.Errorf("%s: the cryptex images have %d bytes of holes to fill (#90) and Preboot has %d bytes free; nothing was written", at, need, free)
		}
	}
	filled := pyjson.New()
	zero := make([]byte, 1<<20)
	for _, name := range names {
		var sum int64
		if len(holes[name]) > 0 {
			f := open(name, os.O_WRONLY)
			if f == nil {
				return nil, fmt.Errorf("%s/%s cannot be written", at, name)
			}
			for _, h := range holes[name] {
				for off := h[0]; off < h[1]; {
					if err := context.Cause(ctx); err != nil {
						f.Close()
						return nil, err
					}
					n, err := f.WriteAt(zero[:min(int64(len(zero)), h[1]-off)], off)
					if err != nil {
						f.Close()
						return nil, err
					}
					off += int64(n)
				}
				sum += h[1] - h[0]
			}
			if err := errors.Join(f.Sync(), f.Close()); err != nil {
				return nil, err
			}
		}
		filled.Set(name, sum)
	}
	if reclone {
		if err := root.Remove(path.Join(current, "os.clone.dmg")); err != nil {
			return nil, err
		}
		if err := a.cmd.run(ctx, "cp", "-c", filepath.Join(at, "os.dmg"), filepath.Join(at, "os.clone.dmg")); err != nil {
			return nil, err
		}
	}
	var left []string
	for _, name := range append(slices.Clone(cryptexImages), "os.clone.dmg") {
		if f := open(name, os.O_RDONLY); f != nil {
			if len(holeMap(f)) > 0 {
				left = append(left, name)
			}
			f.Close()
		}
	}
	if len(left) > 0 {
		slices.Sort(left)
		return nil, fmt.Errorf("%s: holes left in %s (#90)", at, strings.Join(left, ", "))
	}
	return filled, nil
}

// manifestsDir is where `hao verify` reads the installed files' manifests, on Data.
const manifestsDir = "private/var/db/hao/manifests"

var flagNames = []struct {
	bit  uint32
	name string
}{{0x1, "nodump"}, {0x2, "uchg"}, {0x8000, "hidden"}, {0x20000, "schg"}, {0x80000, "restricted"}, {0x100000, "sunlnk"}}

// manifestEntry is {sha256, mode, owner, flags} of REL in the first of ROOTS that has it as a regular file, or nil.
func manifestEntry(ctx context.Context, roots []*os.Root, rel string, count func(int64)) (*pyjson.Object, error) {
	for _, root := range roots {
		info, err := root.Lstat(rel)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		n, err := vol.At(root, rel)
		if err != nil {
			return nil, err
		}
		st, err := n.Lstat()
		n.Close()
		if err != nil {
			return nil, err
		}
		sum, err := work.HashFile(ctx, root, rel, count)
		if err != nil {
			return nil, err
		}
		flags := []string{}
		for _, f := range flagNames {
			if st.Flags&f.bit != 0 {
				flags = append(flags, f.name)
			}
		}
		slices.Sort(flags)
		return pyjson.New().Set("sha256", sum).Set("mode", fmt.Sprintf("%04o", st.Mode&0o7777)).
			Set("owner", fmt.Sprintf("%d:%d", st.Uid, st.Gid)).Set("flags", toList(flags)), nil
	}
	return nil, nil
}

// writeManifests writes one manifest per recipe of the files it declares, as they are installed now that the System is
// sealed: Data/private/var/db/hao/manifests/RECIPE.json, root:wheel 0644. A declared seed file (bytes macOS changes after
// the install) also carries "content": "seed" and its reason.
func writeManifests(ctx context.Context, declared []byte, system, data *os.Root, count func(int64)) (*pyjson.Object, error) {
	v, err := pyjson.Decode(declared)
	top, _ := v.(*pyjson.Object)
	if err != nil || top == nil {
		return nil, errors.New("the list of declared files cannot be read")
	}
	if err := data.MkdirAll(manifestsDir, 0o755); err != nil {
		return nil, err
	}
	own := func(name string, mode uint32) error {
		n, err := vol.At(data, name)
		if err != nil {
			return err
		}
		defer n.Close()
		if err := asRoot(func() error { return n.Chown(0, 0) }); err != nil {
			return err
		}
		return n.Chmod(mode)
	}
	names := slices.Sorted(slices.Values(top.Keys()))
	for _, name := range names {
		if name == "" || strings.ContainsAny(name, "/\x00") || name == "." || name == ".." {
			return nil, fmt.Errorf("the declared recipe %q has no name a file can have", name)
		}
	}
	fileCounts := make([]int, len(names))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(min(runtime.GOMAXPROCS(0), 8))
	for i, name := range names {
		entry := top.Obj(name)
		g.Go(func() error {
			files := pyjson.New()
			for _, f := range entry.List("files") {
				rel, _ := f.(string)
				found, err := manifestEntry(gctx, []*os.Root{system, data}, rel, count)
				if err != nil {
					return err
				}
				if found == nil {
					continue
				}
				if seed := entry.Obj("seed"); seed != nil && seed.Has(rel) {
					found.Set("content", "seed").Set("reason", seed.Get(rel))
				}
				files.Set(rel, found)
			}
			target := path.Join(manifestsDir, name+".json")
			text := pyjson.Dumps(pyjson.New().Set("format", 1).Set("recipe", name).Set("pack", entry.Get("pack")).Set("files", files).Set("dirs", pyjson.New()), 1, true)
			if err := data.WriteFile(target, append(text, '\n'), 0o644); err != nil {
				return err
			}
			if err := own(target, 0o644); err != nil {
				return err
			}
			fileCounts[i] = files.Len()
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	counts := pyjson.New()
	for i, name := range names {
		counts.Set(name, fileCounts[i])
	}
	return counts, own(manifestsDir, 0o755)
}
