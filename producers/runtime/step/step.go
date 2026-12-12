package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sys/unix"

	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/core/pyjson"
	"github.com/lythka/hao/core/work"
)

// Embedded says what Embed did.
type Embedded struct {
	Line     string   // the step's one line for the build's log, as embed_step.py prints it
	Errors   []string // what was refused or missing; the first twenty are in the error Embed returns
	Record   []byte   // usr/lib/hao/install.json as written
	Modified []string // System-relative paths modified or created by Embed
	Removed  []string // System-relative paths removed by Embed
}

// Embed is the hao runtime's step on the System at SYSTEM, after the overlays installed the payload's files.
// PAYLOAD is the complete payload of the recipe's row (its stubs and dyld made). In hao-install.py's order:
//
//  0. the payload must hold exactly what its manifest lists; every file the step reads is copied once into a private
//     folder with its sha256 checked, and only the copies are read;
//  1. every root/ file of the payload must already be at SYSTEM with the payload's bytes (the overlays installed it);
//  2. every program of the embed manifest found with the recorded source hash gets its stub slice in place;
//  3. each replace/ file (usr/lib/dyld) must be in place (its overlay wrote it): nothing is written;
//  4. the AOT cache folders are made or fixed, and caches that do not belong to the installed libhao removed;
//  5. no Mach-O anywhere in SYSTEM may hold a hao stub that does not name its arm slice;
//  6. usr/lib/hao/install.json is written.
//
// A refusal in step 0 writes nothing. Any error of steps 1 to 5, or a required program that was not embedded, is in
// install.json's "errors" and makes Embed fail after the record is written, as the Python exits 1.
func Embed(ctx context.Context, rep *work.Report, system, payload string) (Embedded, error) {
	var out Embedded
	system, payload = realpath(system), realpath(payload)
	refused := func(err error) (Embedded, error) {
		var u *Unsafe
		if errors.As(err, &u) {
			return out, &work.Stop{What: "The hao runtime was not put into the system", Why: "install refused: " + err.Error(),
				Left: "Nothing was written to the system.", Err: err,
				Do: []string{"Make the runtime payload again from the release, then build again."}}
		}
		return out, err
	}
	admitted, err := payloadInventory(payload)
	if err != nil {
		return refused(err)
	}
	staged, err := newStaging()
	if err != nil {
		return out, err
	}
	defer staged.close()
	manifest, replace, hasReplace, recordPath, err := loadPayload(ctx, system, payload, admitted, staged)
	if err != nil {
		return refused(err)
	}
	errs := []string{}

	// the overlays installed every root/ file: each is there with the payload's bytes (read through no link).
	// Verify in parallel against the manifest SHA-256 already verified when staging the payload, preserving sorted order.
	installed := 0
	roots := []string{}
	for _, r := range staged.order {
		if strings.HasPrefix(r, "root/") {
			roots = append(roots, r)
		}
	}
	slices.Sort(roots)
	rootErrs := make([]string, len(roots))
	rootOK := make([]bool, len(roots))
	rg, _ := errgroup.WithContext(ctx)
	rg.SetLimit(min(goruntime.GOMAXPROCS(0), 12))
	for i, rel := range roots {
		idx := i
		r := rel
		wantSHA := admitted[r].sha256
		rg.Go(func() error {
			name := r[len("root/"):]
			p, err := inside(system, name, false)
			var data []byte
			if err == nil {
				var e *osError
				if data, e = readNoFollow(p); e != nil {
					err = e
				}
			}
			if err != nil {
				rootErrs[idx] = fmt.Sprintf("%s (not installed from the overlays: %s)", name, err)
				return nil
			}
			if work.SHA256(data) != wantSHA {
				rootErrs[idx] = name + " (not the payload's file: the overlays install it)"
			} else {
				rootOK[idx] = true
			}
			return nil
		})
	}
	_ = rg.Wait()
	for i := range roots {
		if rootErrs[i] != "" {
			errs = append(errs, rootErrs[i])
		} else if rootOK[i] {
			installed++
		}
	}

	emb, err := embedPrograms(ctx, rep, system, "", manifest, staged, &errs)
	if err != nil {
		return refused(err)
	}
	replaced := []string{}
	if hasReplace {
		if replaced, err = replacedFiles(system, replace, staged, &errs); err != nil {
			return refused(err)
		}
	}
	keep := map[string]bool{}
	for _, r := range staged.order {
		if path.Dir(r) == "root/"+aotDirs[0] {
			keep[path.Base(r)] = true
		}
	}
	dirs, removedAOT := ensureAOTDirs(system, "", &errs, keep, false, nil)
	caches := checkAOTCaches(system, "", &errs, false, nil)
	reported := map[string]bool{}
	for _, x := range errs {
		first, _, _ := strings.Cut(x, " (")
		reported[first] = true
	}
	cli := admitted["root/usr/libexec/hao"].sha256
	if rep != nil {
		rep.PhaseOf("check", "", 0)
	}
	legacy, err := legacyStubs(ctx, rep, system, func(rel string, d []byte) bool { return rel == "usr/libexec/hao" && work.SHA256(d) == cli })
	if err != nil {
		return out, err
	}
	legacyPaths := []string{}
	for _, l := range legacy {
		legacyPaths = append(legacyPaths, l.path)
		if !reported[l.path] {
			errs = append(errs, fmt.Sprintf("%s (%s)", l.path, l.why))
		}
	}
	required, ok := get(manifest, "required").([]any)
	if !manifest.Has("required") {
		required, ok = legacyRequired, true
	}
	if !ok {
		return refused(unsafef("embed/manifest.json: malformed (required is not a list)"))
	}
	for _, r := range required {
		name, _ := r.(string)
		if !slices.Contains(emb.done, name) {
			errs = append(errs, name+" (required, not embedded)")
		}
	}
	stubSum := manifest.Get("stub_sha256")
	if !manifest.Has("stub_sha256") {
		return refused(unsafef("embed/manifest.json: malformed (no stub_sha256)"))
	}
	bundleBound := 0
	for _, p := range emb.bound {
		if slices.Contains(emb.done, p) {
			bundleBound++
		}
	}
	list := func(s []string) []any {
		a := make([]any, len(s))
		for i, x := range s {
			a[i] = x
		}
		return a
	}
	record := pyjson.New().Set("installed_files", installed).Set("embedded", len(emb.done)).
		Set("already_embedded", len(emb.already)).Set("required", required).
		Set("kept_native", list(emb.native)).Set("restubbed", list(emb.restubbed)).
		Set("kept_stubs", list(emb.keptStubs)).Set("legacy_stubs", list(legacyPaths)).
		Set("bundle_bound", bundleBound).Set("missing", list(emb.missing)).
		Set("replaced", list(replaced)).Set("aot_dirs", list(dirs)).Set("aot_caches", caches).
		Set("errors", list(errs)).Set("stub_sha256", stubSum).Set("payload", payloadIdentity(payload))
	text := append(pyjson.Dumps(record, 1, false), '\n')
	if err := writeRecord(system, recordPath, text); err != nil {
		return refused(err)
	}
	out.Record, out.Errors = text, errs
	out.Modified = append(out.Modified, emb.done...)
	out.Modified = append(out.Modified, emb.restubbed...)
	if relRec, rerr := filepath.Rel(system, recordPath); rerr == nil {
		out.Modified = append(out.Modified, filepath.ToSlash(relRec))
	}
	out.Removed = removedAOT
	nCaches := caches.Get("caches")
	out.Line = fmt.Sprintf("hao: %d runtime files from the overlays; embedded %d executables; %d bind their bundle's Info.plist; "+
		"kept %d native; %d restubbed; %d kept hao stubs of another build; %d unbound hao stubs; %d missing; "+
		"replaced %s; AOT dirs %s; AOT caches %v; %d errors", installed, len(emb.done), bundleBound, len(emb.native),
		len(emb.restubbed), len(emb.keptStubs), len(legacy), len(emb.missing), pyList(replaced), pyList(dirs), nCaches, len(errs))
	if len(errs) != 0 {
		return out, &work.Stop{What: "The hao runtime is not whole in this system",
			Why:  fmt.Sprintf("%d errors: %s", len(errs), strings.Join(errs[:min(len(errs), 20)], "; ")),
			Left: "The programs that could be given their launcher have it, and usr/lib/hao/install.json lists every error.",
			Do:   []string{"Check that the system is the release's macOS build and that the overlays were installed first, then build again."}}
	}
	return out, nil
}

func pyList(s []string) string {
	q := make([]string, len(s))
	for i, x := range s {
		q[i] = repr(x)
	}
	return "[" + strings.Join(q, ", ") + "]"
}

// realpath is Python's os.path.realpath: links followed as far as the names exist.
func realpath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	rest := ""
	for q := abs; ; q = filepath.Dir(q) {
		if real, err := filepath.EvalSymlinks(q); err == nil {
			return filepath.Join(real, rest)
		}
		if q == filepath.Dir(q) {
			return abs
		}
		rest = filepath.Join(filepath.Base(q), rest)
	}
}

// StageEmbed is the pure B2 runtime installer+embedder: reads only system and payload,
// stages all root/, replace/, embedded fat binaries, and usr/lib/hao/install.json strictly
// into stageDir, and returns a RuntimeEmbedPlan for disk/image to apply.
func StageEmbed(ctx context.Context, rep *work.Report, system, payload, stageDir string) (Embedded, *producer.RuntimeEmbedPlan, error) {
	var out Embedded
	system, payload = realpath(system), realpath(payload)
	refused := func(err error) (Embedded, *producer.RuntimeEmbedPlan, error) {
		var u *Unsafe
		if errors.As(err, &u) {
			return out, nil, &work.Stop{What: "The hao runtime was not put into the system", Why: "install refused: " + err.Error(),
				Left: "Nothing was written to the system.", Err: err,
				Do: []string{"Make the runtime payload again from the release, then build again."}}
		}
		return out, nil, err
	}
	admitted, err := payloadInventory(payload)
	if err != nil {
		return refused(err)
	}
	staged, err := newStaging()
	if err != nil {
		return out, nil, err
	}
	defer staged.close()
	manifest, replace, hasReplace, recordPath, err := loadPayload(ctx, system, payload, admitted, staged)
	if err != nil {
		return refused(err)
	}
	plan := &producer.RuntimeEmbedPlan{}
	stageFile := func(rel string, data []byte, mode uint32, restrict bool) error {
		dst := filepath.Join(stageDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(dst, data, os.FileMode(mode&0o777)); err != nil {
			return err
		}
		plan.Installs = append(plan.Installs, producer.RuntimeInstallFile{
			Path:     rel,
			Mode:     mode & 0o777,
			Restrict: restrict,
			SHA256:   work.SHA256(data),
		})
		return nil
	}

	// Stage root/ files not already present with matching digest on system.
	roots := []string{}
	for _, r := range staged.order {
		if strings.HasPrefix(r, "root/") {
			roots = append(roots, r)
		}
	}
	slices.Sort(roots)
	installed := 0
	for _, r := range roots {
		if err := context.Cause(ctx); err != nil {
			return out, nil, err
		}
		rel := r[len("root/"):]
		wantSHA := admitted[r].sha256
		if p, ierr := inside(system, rel, false); ierr == nil {
			if have, rerr := readNoFollow(p); rerr == nil && work.SHA256(have) == wantSHA {
				installed++
				continue
			}
		}
		data, err := staged.read(r)
		if err != nil {
			return out, nil, err
		}
		mode := admitted[r].mode & 0o777
		if mode == 0 {
			mode = 0o644
		}
		if rel == "usr/libexec/hao" || strings.HasSuffix(rel, ".dylib") {
			mode = 0o755
		}
		if err := stageFile(rel, data, mode, rel == "usr/libexec/hao"); err != nil {
			return out, nil, fmt.Errorf("hao-runtime stage %s: %w", rel, err)
		}
		installed++
	}

	// Stage replace/ files (e.g. usr/lib/dyld) when source matches and not yet replaced.
	if hasReplace {
		list, err := entries(replace)
		if err != nil {
			return out, nil, err
		}
		for _, e := range list {
			p, err := text(e, "path")
			if err != nil {
				return out, nil, err
			}
			file, err := text(e, "file")
			if err != nil {
				return out, nil, err
			}
			fresh, err := staged.read(path.Join("replace", file))
			if err != nil {
				return out, nil, err
			}
			result, source := get(e, "result_sha256"), get(e, "source_sha256")
			if work.SHA256(fresh) != result {
				return out, nil, fmt.Errorf("hao-runtime replace %s: replacement file corrupt", p)
			}
			if f := openTarget(system, p, false); f != nil {
				var st unix.Stat_t
				_ = unix.Fstat(int(f.Fd()), &st)
				buf, rerr := os.ReadFile(filepath.Join(system, filepath.FromSlash(p)))
				f.Close()
				if rerr != nil {
					return out, nil, rerr
				}
				if work.SHA256(buf) == result {
					continue
				}
				if work.SHA256(buf) != source || st.Nlink != 1 {
					continue // let replacedFiles report mismatch / hardlink refusal
				}
			}
			if err := stageFile(p, fresh, 0o755, true); err != nil {
				return out, nil, fmt.Errorf("hao-runtime stage replace %s: %w", p, err)
			}
		}
	}

	errs := []string{}
	emb, err := embedPrograms(ctx, rep, system, stageDir, manifest, staged, &errs)
	if err != nil {
		return refused(err)
	}
	plan.Rewrites = emb.staged

	replaced := []string{}
	if hasReplace {
		if replaced, err = replacedFiles(system, replace, staged, &errs); err != nil {
			return refused(err)
		}
	}
	keep := map[string]bool{}
	for _, r := range staged.order {
		if path.Dir(r) == "root/"+aotDirs[0] {
			keep[path.Base(r)] = true
		}
	}
	dirs, removedAOT := ensureAOTDirs(system, stageDir, &errs, keep, true, &plan.EnsureDirs)
	var staleAOT []string
	caches := checkAOTCaches(system, stageDir, &errs, true, &staleAOT)
	plan.Removals = append(plan.Removals, removedAOT...)
	plan.Removals = append(plan.Removals, staleAOT...)

	reported := map[string]bool{}
	for _, x := range errs {
		first, _, _ := strings.Cut(x, " (")
		reported[first] = true
	}
	cli := admitted["root/usr/libexec/hao"].sha256
	if rep != nil {
		rep.PhaseOf("check", "", 0)
	}
	legacy, err := legacyStubs(ctx, rep, system, func(rel string, d []byte) bool { return rel == "usr/libexec/hao" && work.SHA256(d) == cli })
	if err != nil {
		return out, nil, err
	}
	stagedSet := map[string]bool{}
	for _, p := range emb.staged {
		stagedSet[p] = true
	}
	legacyPaths := []string{}
	for _, l := range legacy {
		if stagedSet[l.path] {
			continue // restubbed & verified in StageDir
		}
		legacyPaths = append(legacyPaths, l.path)
		if !reported[l.path] {
			errs = append(errs, fmt.Sprintf("%s (%s)", l.path, l.why))
		}
	}
	required, ok := get(manifest, "required").([]any)
	if !manifest.Has("required") {
		required, ok = legacyRequired, true
	}
	if !ok {
		return refused(unsafef("embed/manifest.json: malformed (required is not a list)"))
	}
	for _, r := range required {
		name, _ := r.(string)
		if !slices.Contains(emb.done, name) {
			errs = append(errs, name+" (required, not embedded)")
		}
	}
	stubSum := manifest.Get("stub_sha256")
	if !manifest.Has("stub_sha256") {
		return refused(unsafef("embed/manifest.json: malformed (no stub_sha256)"))
	}
	bundleBound := 0
	for _, p := range emb.bound {
		if slices.Contains(emb.done, p) {
			bundleBound++
		}
	}
	list := func(s []string) []any {
		a := make([]any, len(s))
		for i, x := range s {
			a[i] = x
		}
		return a
	}
	record := pyjson.New().Set("installed_files", installed).Set("embedded", len(emb.done)).
		Set("already_embedded", len(emb.already)).Set("required", required).
		Set("kept_native", list(emb.native)).Set("restubbed", list(emb.restubbed)).
		Set("kept_stubs", list(emb.keptStubs)).Set("legacy_stubs", list(legacyPaths)).
		Set("bundle_bound", bundleBound).Set("missing", list(emb.missing)).
		Set("replaced", list(replaced)).Set("aot_dirs", list(dirs)).Set("aot_caches", caches).
		Set("errors", list(errs)).Set("stub_sha256", stubSum).Set("payload", payloadIdentity(payload))
	text := append(pyjson.Dumps(record, 1, false), '\n')
	relRec := "usr/lib/hao/install.json"
	if r, rerr := filepath.Rel(system, recordPath); rerr == nil {
		relRec = filepath.ToSlash(r)
	}
	if err := stageFile(relRec, text, 0o644, false); err != nil {
		return refused(err)
	}
	out.Record, out.Errors = text, errs
	out.Modified = append(out.Modified, emb.done...)
	out.Modified = append(out.Modified, emb.restubbed...)
	out.Modified = append(out.Modified, relRec)
	out.Removed = plan.Removals
	nCaches := caches.Get("caches")
	out.Line = fmt.Sprintf("hao: %d runtime files from the overlays; embedded %d executables; %d bind their bundle's Info.plist; "+
		"kept %d native; %d restubbed; %d kept hao stubs of another build; %d unbound hao stubs; %d missing; "+
		"replaced %s; AOT dirs %s; AOT caches %v; %d errors", installed, len(emb.done), bundleBound, len(emb.native),
		len(emb.restubbed), len(emb.keptStubs), len(legacyPaths), len(emb.missing), pyList(replaced), pyList(dirs), nCaches, len(errs))
	if len(errs) != 0 {
		plan.StopErr = &work.Stop{What: "The hao runtime is not whole in this system",
			Why:  fmt.Sprintf("%d errors: %s", len(errs), strings.Join(errs[:min(len(errs), 20)], "; ")),
			Left: "The programs that could be given their launcher have it, and usr/lib/hao/install.json lists every error.",
			Do:   []string{"Check that the system is the release's macOS build and that the overlays were installed first, then build again."}}
	}
	return out, plan, nil
}

// InstallFiles copies the verified payload's root/ files and replace/ fixes (usr/lib/dyld) into SYSTEM
// when not already installed by overlays, preserving every payload-manifest and source-hash invariant.
func InstallFiles(ctx context.Context, rep *work.Report, system, payload string) ([]string, error) {
	system, payload = realpath(system), realpath(payload)
	admitted, err := payloadInventory(payload)
	if err != nil {
		return nil, err
	}
	staged, err := newStaging()
	if err != nil {
		return nil, err
	}
	defer staged.close()
	_, replace, hasReplace, _, err := loadPayload(ctx, system, payload, admitted, staged)
	if err != nil {
		return nil, err
	}
	topFD, err := unix.Open(system, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, oserr(err, system)
	}
	top := os.NewFile(uintptr(topFD), system)
	defer top.Close()

	ensureDirAt := func(parts []string) (*os.File, error) {
		curFD, err := unix.FcntlInt(top.Fd(), unix.F_DUPFD_CLOEXEC, 0)
		if err != nil {
			return nil, err
		}
		cur := os.NewFile(uintptr(curFD), system)
		for _, seg := range parts {
			fd, err := unix.Openat(int(cur.Fd()), seg, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
			if errors.Is(err, unix.ENOENT) {
				if merr := unix.Mkdirat(int(cur.Fd()), seg, 0o755); merr != nil && !errors.Is(merr, unix.EEXIST) {
					cur.Close()
					return nil, oserr(merr, seg)
				}
				fd, err = unix.Openat(int(cur.Fd()), seg, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
				if err == nil && os.Geteuid() == 0 {
					_ = unix.Fchown(fd, 0, 0)
				}
			}
			cur.Close()
			if err != nil {
				return nil, oserr(err, seg)
			}
			cur = os.NewFile(uintptr(fd), seg)
		}
		return cur, nil
	}

	const sfRestricted = 0x00080000
	installOne := func(rel string, data []byte, mode uint32, restrict bool) error {
		parts, err := relative(rel)
		if err != nil {
			return err
		}
		dir, err := ensureDirAt(parts[:len(parts)-1])
		if err != nil {
			return err
		}
		defer dir.Close()
		leaf := parts[len(parts)-1]
		dstPath := filepath.Join(system, filepath.FromSlash(rel))
		if os.Geteuid() == 0 {
			_ = unix.Chflags(dstPath, 0)
		}
		if err := publish(dir, leaf, data, mode&0o777); err != nil {
			return err
		}
		if restrict && os.Geteuid() == 0 {
			_ = unix.Chflags(dstPath, sfRestricted)
		}
		return nil
	}

	var installedPaths []string
	roots := []string{}
	for _, r := range staged.order {
		if strings.HasPrefix(r, "root/") {
			roots = append(roots, r)
		}
	}
	slices.Sort(roots)
	for _, r := range roots {
		if err := context.Cause(ctx); err != nil {
			return nil, err
		}
		rel := r[len("root/"):]
		wantSHA := admitted[r].sha256
		if p, ierr := inside(system, rel, false); ierr == nil {
			if have, rerr := readNoFollow(p); rerr == nil && work.SHA256(have) == wantSHA {
				installedPaths = append(installedPaths, rel)
				continue
			}
		}
		data, err := staged.read(r)
		if err != nil {
			return nil, err
		}
		mode := admitted[r].mode & 0o777
		if mode == 0 {
			mode = 0o644
		}
		if rel == "usr/libexec/hao" || strings.HasSuffix(rel, ".dylib") {
			mode = 0o755
		}
		if err := installOne(rel, data, mode, rel == "usr/libexec/hao"); err != nil {
			return nil, fmt.Errorf("hao-runtime install %s: %w", rel, err)
		}
		installedPaths = append(installedPaths, rel)
	}

	if hasReplace {
		list, err := entries(replace)
		if err != nil {
			return nil, err
		}
		for _, e := range list {
			p, err := text(e, "path")
			if err != nil {
				return nil, err
			}
			file, err := text(e, "file")
			if err != nil {
				return nil, err
			}
			fresh, err := staged.read(path.Join("replace", file))
			if err != nil {
				return nil, err
			}
			result, source := get(e, "result_sha256"), get(e, "source_sha256")
			if work.SHA256(fresh) != result {
				return nil, fmt.Errorf("hao-runtime replace %s: replacement file corrupt", p)
			}
			if f := openTarget(system, p, false); f != nil {
				var st unix.Stat_t
				_ = unix.Fstat(int(f.Fd()), &st)
				var buf []byte
				buf, err = os.ReadFile(filepath.Join(system, filepath.FromSlash(p)))
				f.Close()
				if err != nil {
					return nil, err
				}
				if work.SHA256(buf) == result {
					installedPaths = append(installedPaths, p)
					continue
				}
				if work.SHA256(buf) != source {
					continue // let Embed report source hash mismatch
				}
				if st.Nlink != 1 {
					continue // let Embed report hard link refusal
				}
			}
			if err := installOne(p, fresh, 0o755, true); err != nil {
				return nil, fmt.Errorf("hao-runtime replace %s: %w", p, err)
			}
			installedPaths = append(installedPaths, p)
		}
	}
	return installedPaths, nil
}

// writeRecord writes install.json in its folder under SYSTEM, replaced by rename.
func writeRecord(system, recordPath string, text []byte) error {
	rel, err := filepath.Rel(system, filepath.Dir(recordPath))
	if err != nil {
		return err
	}
	parts, err := relative(rel)
	if err != nil {
		return err
	}
	fd, err := unix.Open(system, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return oserr(err, system)
	}
	top := os.NewFile(uintptr(fd), system)
	dir, _, err := dirAt(top, parts)
	top.Close()
	if err != nil {
		return err
	}
	defer dir.Close()
	return publish(dir, "install.json", text, 0o644)
}
