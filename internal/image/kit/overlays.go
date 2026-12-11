package kit

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sys/unix"

	"github.com/lythka/hao/internal/core/delta"
	"github.com/lythka/hao/internal/core/producer"
	"github.com/lythka/hao/internal/core/pyjson"
	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/engine/patch"
	"github.com/lythka/hao/internal/engine/recipe"
	"github.com/lythka/hao/internal/engine/schema3"
	"github.com/lythka/hao/internal/image/kit/files"
	"howett.net/plist"
)

func (m *maker) overlays() error {
	relative := filepath.Join(stepDir(m.plan.Steps[1].Stage, m.plan.Steps[1].Name, 1), "inputs", "golden_gate_userspace", "filesystem.dmg")
	dmgPath := filepath.Join(m.checked["golden_gate_userspace"], "filesystem.dmg")
	sum, haveSum := m.knownDigest(dmgPath)

	var dmgRoot *os.Root
	if !haveSum {
		var err error
		dmgRoot, err = os.OpenRoot(m.checked["golden_gate_userspace"])
		if err != nil {
			return err
		}
		defer dmgRoot.Close()
	}

	inventoryCached := haveSum && m.restoreCachedInventory(sum, m.at("copy-inventory.json"))

	var inv *inventoryData
	g, gctx := errgroup.WithContext(m.ctx)
	if !haveSum {
		g.Go(func() error {
			var derr error
			sum, derr = files.Digest(gctx, dmgRoot, "filesystem.dmg", m.rep)
			if derr == nil {
				m.recordKnown(dmgPath, map[string]string{"": sum})
			}
			return derr
		})
	}
	g.Go(func() error {
		_, err := producer.Default().Run(gctx, producer.OpApple27Mount, producer.Request{
			Report: m.rep,
			Settings: producer.MountRequest{
				WorkDir:   m.temp,
				ImagePath: m.at(relative),
				Options:   []string{"-owners", "off"},
				Use: func(root *os.Root) error {
					var version struct {
						Build string `plist:"ProductBuildVersion"`
					}
					b, err := root.ReadFile("System/Library/CoreServices/SystemVersion.plist")
					if err != nil {
						return err
					}
					if _, err := plist.Unmarshal(b, &version); err != nil {
						return err
					}
					if version.Build != m.a.Golden {
						return fmt.Errorf("the system image is build %s, expected %s", version.Build, m.a.Golden)
					}
					if inventoryCached {
						return m.overlayFiles(gctx, root.Name())
					}
					mg, mgctx := errgroup.WithContext(gctx)
					mg.Go(func() error {
						return m.overlayFiles(mgctx, root.Name())
					})
					mg.Go(func() error {
						var ierr error
						inv, ierr = scanInventory(mgctx, root)
						return ierr
					})
					return mg.Wait()
				},
			},
		})
		return err
	})
	if err := g.Wait(); err != nil {
		return err
	}
	if inventoryCached {
		return nil
	}
	outInv := m.at("copy-inventory.json")
	if err := writeInventory(outInv, sum, inv); err != nil {
		return err
	}
	m.saveCachedInventory(sum, outInv)
	return nil
}

func (m *maker) cachedInventoryPath(sum string) string {
	if m.Top == "" || len(sum) != 64 {
		return ""
	}
	return filepath.Join(m.Top, "store", "tmp", "copy-inventory-cache", sum+".json")
}

// restoreCachedInventory reuses a previously scanned copy-inventory.json for the exact filesystem.dmg SHA-256,
// avoiding a 517k-entry walk of the mounted DMG on repeat builds.
func (m *maker) restoreCachedInventory(sum, dst string) bool {
	src := m.cachedInventoryPath(sum)
	if src == "" {
		return false
	}
	raw, err := os.ReadFile(src)
	if err != nil {
		return false
	}
	var hdr struct {
		Format int    `json:"format"`
		Hash   string `json:"image_sha256"`
		Files  int    `json:"files"`
	}
	if err := json.Unmarshal(raw, &hdr); err != nil || hdr.Format != 1 || hdr.Hash != sum || hdr.Files <= 0 {
		return false
	}
	if err := os.WriteFile(dst, raw, 0o644); err != nil {
		return false
	}
	return true
}

func (m *maker) saveCachedInventory(sum, src string) {
	dst := m.cachedInventoryPath(sum)
	if dst == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return
	}
	raw, err := os.ReadFile(src)
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".inv-*")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		_ = os.Remove(tmpName)
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return
	}
	_ = os.Chmod(tmpName, 0o644)
	if err := os.Rename(tmpName, dst); err != nil {
		_ = os.Remove(tmpName)
	}
}
func (m *maker) overlayFiles(ctx context.Context, system string) error {
	out := filepath.Join(m.temp, "overlays")
	packs, err := m.tree.PlanPacks(m.plan)
	if err != nil {
		return err
	}
	expanded := map[string]string{"kdk": m.at("kdk", m.kdk)}
	res, err := recipe.Make(ctx, m.rep, recipe.Config{Tree: m.tree, Set: m.setPath, Target: m.targetPath, Golden: m.a.Golden, Donor: m.a.Donor, Out: out, System: system, Packs: packs, Builds: m.builds, Checked: m.checked, Expanded: expanded, Edits: m.Edits})
	if err != nil {
		return err
	}
	opts := recipe.InstallOptions{System: system, Pinned: map[string]string{}}
	if folder := m.builds[m.a.CacheHook]; folder != "" {
		var inv struct {
			Files []struct {
				View, Path, SHA256 string
				Identity           string `json:"code_identity"`
			}
		}
		file := filepath.Join(folder, "cache", "inputs.json")
		if err := read(file, &inv); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		made := map[string]string{}
		for _, o := range res.Report {
			for _, p := range o.Paths {
				made[p] = o.Pack
			}
		}
		for _, f := range inv.Files {
			if f.View != "system" {
				continue
			}
			p := strings.TrimLeft(f.Path, "/")
			if !fs.ValidPath(p) {
				return fmt.Errorf("invalid cache input path %q", p)
			}
			if pack := made[p]; pack != "" && f.Identity != "" {
				bytes, err := os.ReadFile(filepath.Join(out, pack, "files", p))
				if err != nil {
					return err
				}
				id, err := codeIdentity(bytes)
				if err != nil {
					return fmt.Errorf("%s: %w", p, err)
				}
				if id == f.Identity {
					continue
				}
			}
			opts.Pinned[p] = f.SHA256
		}
	}
	plan, err := m.tree.InstallPlan(m.plan.Steps, res, out, opts)
	if err != nil {
		return err
	}
	packFile := m.at("patches.haop")
	if pk, perr := m.emitPatchPack(ctx, system, expanded, packFile); perr == nil && pk != nil {
		direct := annotatePackFiles(plan, pk)
		if m.rep != nil && direct > 0 {
			m.rep.Log(work.Info, fmt.Sprintf("patches.haop: %d edited files applied directly at assembly (not duplicated in overlay-files)", direct))
		}
	} else if perr != nil {
		_ = os.Remove(packFile)
		if m.rep != nil {
			m.rep.Log(work.Warn, "patches.haop direct-apply skipped (falling back to staged overlay-files): "+perr.Error())
		}
	}
	b := pyjson.Dumps(plan, 2, false)
	if err := os.WriteFile(m.at("overlay-plan.json"), append(b, '\n'), 0644); err != nil {
		return err
	}
	var install struct {
		Steps []struct {
			Files []struct {
				Path         string
				Pack         string
				PatchRecipes []string `json:"patch_recipes"`
			}
		}
	}
	if err := json.Unmarshal(b, &install); err != nil {
		return err
	}
	for _, s := range install.Steps {
		for _, f := range s.Files {
			if len(f.PatchRecipes) > 0 {
				continue // applied directly from kit/patches.haop onto the target volume
			}
			if !fs.ValidPath(f.Path) || f.Path == "." || !plain(f.Pack) {
				return fmt.Errorf("invalid overlay path %q in pack %q", f.Path, f.Pack)
			}
			from := filepath.Join(out, f.Pack, "files", f.Path)
			to := m.at("overlay-files", f.Path)
			if err := os.MkdirAll(filepath.Dir(to), 0755); err != nil {
				return err
			}
			if err := os.Link(from, to); err != nil {
				return err
			}
		}
	}
	if err := m.emitSchema3Plan(m.at("schema3-plan.json")); err != nil {
		return err
	}
	return nil
}

// emitSchema3Plan discovers categorized patches/{system,kernel,...}/*.patch.json under m.Top,
// selects the patches active for this kit's steps, and writes a digest-verified schema3-plan.json.
func (m *maker) emitSchema3Plan(dst string) error {
	patchesRoot := filepath.Join(m.Top, "patches")
	all, err := schema3.Discover(patchesRoot)
	if err != nil || len(all) == 0 {
		return err
	}
	wanted := map[string]bool{}
	for _, s := range m.plan.Steps {
		wanted[s.Name] = true
		if s.Name == "golden-gate-hd4000-planes" {
			wanted["hd4000-planes"] = true
		}
	}
	var subset []*schema3.Patch
	var exp, dev []string
	for _, p := range all {
		if !wanted[p.ID] {
			continue
		}
		subset = append(subset, p)
		switch p.Status {
		case delta.StatusExperimental:
			exp = append(exp, p.ID)
		case delta.StatusDev:
			dev = append(dev, p.ID)
		}
	}
	if len(subset) == 0 {
		return nil
	}
	cpuFlags := append(append([]string(nil), m.target.HardwareProfile.CPU.Flags...), m.target.HardwareProfile.CPU.Leafs...)
	env := schema3.TargetEnv{
		OS:       m.a.Golden,
		Donor:    m.a.Donor,
		CPU:      "x86_64",
		CPUFlags: cpuFlags,
		Firmware: m.target.Facts.Firmware,
	}
	if len(m.target.Facts.GPU) > 0 {
		env.GPU = m.target.Facts.GPU[0]
	}
	plan, err := schema3.Plan(subset, env, schema3.SelectOptions{
		EnableExperimental: exp,
		IncludeDev:         dev,
	})
	if err != nil {
		return err
	}
	if err := schema3.WritePlanFile(dst, plan); err != nil {
		return err
	}
	return m.stageSchema3Sources(plan)
}

// stageSchema3Sources stages every artifact:<row> and file:<rel> referenced by plan.Selected
// into the kit so assemble can resolve them via schema3.KitSource without reading outside the kit.
func (m *maker) stageSchema3Sources(plan *schema3.PlanResult) error {
	if plan == nil {
		return nil
	}
	if m.schema3Artifacts == nil {
		m.schema3Artifacts = map[string]string{}
	}
	if m.schema3Generated == nil {
		m.schema3Generated = map[string]string{}
	}
	for _, entry := range plan.Selected {
		id := entry.Patch.ID
		if producer.Default().NeedsStage(id) || id == "golden-gate-control-center-guards" || id == "golden-gate-native-identities" ||
			id == "opencore-user" || id == "golden-gate-live-text-service" ||
			id == "golden-gate-model-gates-mbp92" || strings.HasPrefix(id, "oclp-") {
			// Native Go steps, OCLP hardware-layer patches, and cryptex model-gates do not stage via schema3-artifacts.
			continue
		}
		for _, ins := range entry.Patch.Install {
			scheme, rest, ok := strings.Cut(ins.From, ":")
			if !ok || rest == "" {
				continue
			}
			switch scheme {
			case "artifact":
				row, _, _ := strings.Cut(rest, "/")
				if row == "" || m.schema3Artifacts[row] != "" {
					continue
				}
				if m.Rows != nil {
					if err := os.MkdirAll(m.at("schema3-artifacts"), 0o755); err != nil {
						return err
					}
					rel := filepath.Join("schema3-artifacts", row)
					if err := m.stage(row, m.at(rel)); err != nil {
						return fmt.Errorf("schema3 %s: stage artifact %s: %w", entry.Patch.ID, row, err)
					}
					m.schema3Artifacts[row] = filepath.ToSlash(rel)
				}
			case "file":
				clean := strings.TrimLeft(filepath.ToSlash(rest), "/")
				src := filepath.Join(m.Top, filepath.FromSlash(clean))
				if exists(src) {
					dst := m.at("schema3-files", filepath.FromSlash(clean))
					if !exists(dst) {
						if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
							return err
						}
						if err := m.copy(src, dst); err != nil {
							return fmt.Errorf("schema3 %s: stage file %s: %w", entry.Patch.ID, clean, err)
						}
					}
					m.hasSchema3Files = true
				}
			case "generated":
				key, _, _ := strings.Cut(rest, "/")
				if key != "" && m.builds[key] != "" {
					if rel, err := filepath.Rel(m.share, m.builds[key]); err == nil && !strings.HasPrefix(rel, "..") {
						m.schema3Generated[key] = filepath.ToSlash(rel)
					}
				}
			}
		}
	}
	return nil
}

// emitPatchPack writes kit/patches.haop (copying a pre-built --pack or compiling via recipe.BuildPack)
// and returns the opened pack index so overlay-plan.json can mark pack-eligible edited files.
func (m *maker) emitPatchPack(ctx context.Context, system string, expanded map[string]string, dst string) (*patch.Pack, error) {
	if m.PackPath != "" {
		raw, err := os.ReadFile(m.PackPath)
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(dst, raw, 0o644); err != nil {
			return nil, err
		}
	} else {
		bp, err := recipe.BuildPack(ctx, recipe.BuildPackConfig{
			Tree:     m.tree,
			Set:      m.setPath,
			Target:   m.targetPath,
			Golden:   m.a.Golden,
			Donor:    m.a.Donor,
			System:   system,
			Scope:    patch.ScopeLocal,
			Out:      dst,
			Checked:  m.checked,
			Expanded: expanded,
			Builds:   m.builds,
		})
		if err != nil {
			return nil, err
		}
		if bp.Patches == 0 {
			_ = os.Remove(dst)
			return nil, nil
		}
		if bp.SHA256 != "" {
			m.recordKnown(dst, map[string]string{"": bp.SHA256})
		}
	}
	f, err := os.Open(dst)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	return patch.OpenUnchecked(f, st.Size())
}

// annotatePackFiles marks every edited file entry in PLAN that can be streamed directly from PK
// (using only patch.InputName on the target volume) with "patch_recipes": [r1, ...], returning the count.
func annotatePackFiles(plan *pyjson.Object, pk *patch.Pack) int {
	if plan == nil || pk == nil {
		return 0
	}
	// Index single-source InputName-only entries by path.
	byPath := map[string][]patch.Entry{}
	for _, e := range pk.Index().Patches {
		if e.Input == "" || e.Kind == patch.KindLate {
			continue
		}
		singleInput := len(e.Sources) > 0
		for _, s := range e.Sources {
			if s.Name != patch.InputName {
				singleInput = false
				break
			}
		}
		if singleInput {
			byPath[e.Path] = append(byPath[e.Path], e)
		}
	}
	findChain := func(rel, baseSHA, wantSHA string) []string {
		entries := byPath[rel]
		if len(entries) == 0 {
			return nil
		}
		var recipes []string
		visited := map[string]bool{baseSHA: true}
		cur := baseSHA
		for len(recipes) < 16 {
			if cur == wantSHA && len(recipes) > 0 {
				return recipes
			}
			var next *patch.Entry
			for i := range entries {
				if entries[i].Input == cur && !visited[entries[i].Output.SHA256] {
					next = &entries[i]
					break
				}
			}
			if next == nil {
				return nil
			}
			recipes = append(recipes, next.Recipe)
			cur = next.Output.SHA256
			visited[cur] = true
		}
		return nil
	}
	marked := 0
	steps, _ := plan.Get("steps").([]any)
	for _, rawStep := range steps {
		so, ok := rawStep.(*pyjson.Object)
		if !ok {
			continue
		}
		filesList, _ := so.Get("files").([]any)
		for _, rawFile := range filesList {
			fo, ok := rawFile.(*pyjson.Object)
			if !ok {
				continue
			}
			baseObj, _ := fo.Get("base").(*pyjson.Object)
			if baseObj == nil {
				continue
			}
			edited, _ := baseObj.Get("edited").(bool)
			if !edited {
				continue
			}
			rel, _ := fo.Get("path").(string)
			wantSHA, _ := fo.Get("sha256").(string)
			baseSHA, _ := baseObj.Get("sha256").(string)
			if rel == "" || wantSHA == "" || baseSHA == "" {
				continue
			}
			if chain := findChain(rel, baseSHA, wantSHA); len(chain) > 0 {
				list := make([]any, len(chain))
				for i, r := range chain {
					list[i] = r
				}
				fo.Set("patch_recipes", list)
				marked++
			}
		}
	}
	return marked
}

type invRecord struct {
	path  string
	group int64
	size  int64
}

type inventoryData struct {
	records []invRecord
	unread  []string
	total   int64
}

// Inventory counts hardlinked files once. Groups are identifiers internal to
// this file. Assigning them in path order makes the census repeatable.
func inventory(ctx context.Context, root *os.Root, sum, out string) error {
	data, err := scanInventory(ctx, root)
	if err != nil {
		return err
	}
	return writeInventory(out, sum, data)
}

type invItem struct {
	rel    string
	isDir  bool
	unread bool
	dev    int32
	ino    uint64
	size   int64
	child  *invNode
}

type invNode struct {
	items []invItem
}

func scanInventory(ctx context.Context, root *os.Root) (*inventoryData, error) {
	top, err := root.Open(".")
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return &inventoryData{unread: []string{"."}}, nil
		}
		return nil, err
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

	var walk func(dir *os.File, relDir string) (*invNode, error)
	walk = func(dir *os.File, relDir string) (*invNode, error) {
		defer dir.Close()
		if err := context.Cause(walkCtx); err != nil {
			return nil, err
		}
		names, err := dir.Readdirnames(-1)
		if err != nil {
			if errors.Is(err, os.ErrPermission) {
				return &invNode{items: []invItem{{rel: relDir, isDir: true, unread: true}}}, nil
			}
			return nil, err
		}
		slices.Sort(names)
		dirFd := int(dir.Fd())
		node := &invNode{items: make([]invItem, len(names))}
		type pendingDir struct {
			idx int
			sub string
			rel string
		}
		var subdirs []pendingDir
		for i, name := range names {
			if err := context.Cause(walkCtx); err != nil {
				return nil, err
			}
			rel := name
			if relDir != "." {
				rel = relDir + "/" + name
			}
			var st unix.Stat_t
			if err := unix.Fstatat(dirFd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				if errors.Is(err, unix.EACCES) || errors.Is(err, unix.EPERM) {
					node.items[i] = invItem{rel: rel, unread: true}
					continue
				}
				return nil, &os.PathError{Op: "fstatat", Path: rel, Err: err}
			}
			if st.Mode&unix.S_IFMT == unix.S_IFDIR {
				node.items[i] = invItem{rel: rel, isDir: true}
				subdirs = append(subdirs, pendingDir{idx: i, sub: name, rel: rel})
				continue
			}
			var size int64
			if st.Mode&unix.S_IFMT == unix.S_IFREG {
				size = st.Size
			}
			node.items[i] = invItem{rel: rel, dev: st.Dev, ino: st.Ino, size: size}
		}
		for _, sd := range subdirs {
			if err := context.Cause(walkCtx); err != nil {
				return nil, err
			}
			fd, err := unix.Openat(dirFd, sd.sub, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
			if err != nil {
				if errors.Is(err, unix.EACCES) || errors.Is(err, unix.EPERM) {
					node.items[sd.idx].unread = true
					continue
				}
				return nil, &os.PathError{Op: "openat", Path: sd.rel, Err: err}
			}
			child := os.NewFile(uintptr(fd), sd.sub)
			select {
			case sem <- struct{}{}:
				wg.Add(1)
				go func(idx int, f *os.File, r string) {
					defer wg.Done()
					defer func() { <-sem }()
					cn, err := walk(f, r)
					if err != nil {
						fail(err)
						return
					}
					node.items[idx].child = cn
				}(sd.idx, child, sd.rel)
			default:
				cn, err := walk(child, sd.rel)
				if err != nil {
					return nil, err
				}
				node.items[sd.idx].child = cn
			}
		}
		return node, nil
	}

	rootNode, err := walk(top, ".")
	if err != nil {
		fail(err)
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	if err := context.Cause(ctx); err != nil {
		return nil, err
	}

	type inode struct {
		device int32
		number uint64
	}
	groups := map[inode]int{}
	out := &inventoryData{unread: []string{}}
	var emit func(n *invNode)
	emit = func(n *invNode) {
		if n == nil {
			return
		}
		for _, it := range n.items {
			if it.unread {
				out.unread = append(out.unread, it.rel)
				continue
			}
			if it.isDir {
				emit(it.child)
				continue
			}
			key := inode{it.dev, it.ino}
			group, ok := groups[key]
			if !ok {
				group = len(groups)
				groups[key] = group
				out.total += it.size
			}
			out.records = append(out.records, invRecord{path: it.rel, group: int64(group), size: it.size})
		}
	}
	emit(rootNode)
	slices.Sort(out.unread)
	slices.SortFunc(out.records, func(a, b invRecord) int { return strings.Compare(a.path, b.path) })
	return out, nil
}

// writeInventory stream-writes copy-inventory.json in the exact 2-space indented format of json.MarshalIndent
// without materializing a 500k-entry map and monolithic output buffer in memory.
func writeInventory(out, sum string, data *inventoryData) error {
	f, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	w := bufio.NewWriterSize(f, 256*1024)
	var werr error
	writeStr := func(s string) {
		if werr == nil {
			_, werr = w.WriteString(s)
		}
	}
	writeBytes := func(b []byte) {
		if werr == nil {
			_, werr = w.Write(b)
		}
	}
	writeJSONStr := func(s string) {
		if werr != nil {
			return
		}
		b, err := json.Marshal(s)
		if err != nil {
			werr = err
			return
		}
		_, werr = w.Write(b)
	}
	var numBuf [32]byte
	writeInt := func(n int64) {
		writeBytes(strconv.AppendInt(numBuf[:0], n, 10))
	}

	writeStr("{\n  \"bytes\": ")
	writeInt(data.total)
	if len(data.records) == 0 {
		writeStr(",\n  \"entries\": {},\n  \"files\": 0,\n  \"format\": 1,\n  \"image_sha256\": ")
	} else {
		writeStr(",\n  \"entries\": {\n")
		for i, r := range data.records {
			if i > 0 {
				writeStr(",\n")
			}
			writeStr("    ")
			writeJSONStr(r.path)
			writeStr(": [\n      ")
			writeInt(r.group)
			writeStr(",\n      ")
			writeInt(r.size)
			writeStr("\n    ]")
		}
		writeStr("\n  },\n  \"files\": ")
		writeInt(int64(len(data.records)))
		writeStr(",\n  \"format\": 1,\n  \"image_sha256\": ")
	}
	writeJSONStr(sum)
	if len(data.unread) == 0 {
		writeStr(",\n  \"unread\": []\n}\n")
	} else {
		writeStr(",\n  \"unread\": [\n")
		for i, u := range data.unread {
			if i > 0 {
				writeStr(",\n")
			}
			writeStr("    ")
			writeJSONStr(u)
		}
		writeStr("\n  ]\n}\n")
	}
	if werr != nil {
		f.Close()
		return werr
	}
	if err := w.Flush(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
