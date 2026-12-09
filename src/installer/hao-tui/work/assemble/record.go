package assemble

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
)

// build.json is the record of a run, with golden-image.py's fields: what was configured, every step and command, the
// volumes, and how it ended. A failed run's record decides whether another run may go on where it stopped.

// resumable are the layers a failed run can be continued at, and why running them again over what the failed attempt left
// is safe. The layers before one must all have completed. Every other layer edits files in place (the recipes, the
// snapshot, the posts) or makes the volumes (layout, group-volumes): those start from an empty disk.
var resumable = map[string]string{
	"cache-build":  "reads prepared target views and writes only private cache scratch on Data; verified output is reused",
	"boot-and-esp": "install-role writes into a group folder removed first; the ESP copy writes the same files again",
	"hardware":     "OCLP's install_new_file replaces each destination; RSRRepair and the record plist are rewritten",
	"posts": "only when no post recipe started: the step remounts System read-only and runs every recipe from the first " +
		"(laptop 1, 11-16: the System unmount at its start was refused by a process of the Recovery)",
}

// resumableOrder is resumable's order in the refusal's text.
var resumableOrder = []string{"cache-build", "boot-and-esp", "hardware", "posts"}

// afterSnapshot are the layers a run that failed after its snapshot continues at, and why that is safe.
var afterSnapshot = []string{"posts", "efi-bundle"}

const afterSnapshotWhy = "after the snapshot the System is only read: the posts write Data, Preboot, Recovery and the ESP and " +
	"efi-bundle exports the ESP. The post steps the failed run completed are kept; the rest run in set " +
	"order from the first that did not complete, which runs again over what it left"

// FinishKinds are what a build may leave to the target's finish: the firmlinks (the tool needs AMFI relaxed) and the boot
// snapshot, which has to follow them.
var FinishKinds = []string{"firmlinks", "snapshot"}

// finishKinds are the configuration's finish kinds, checked: known, and the snapshot left to the target whenever the
// firmlinks are.
func finishKinds(c *Config) ([]string, error) {
	var unknown []string
	for _, k := range c.Finish {
		if !slices.Contains(FinishKinds, k) {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		return nil, fmt.Errorf("finish: unknown kinds %s (known: %s)", strings.Join(slices.Compact(unknown), ", "), strings.Join(FinishKinds, ", "))
	}
	if slices.Contains(c.Finish, "firmlinks") && !slices.Contains(c.Finish, "snapshot") {
		return nil, errors.New("finish: firmlinks left to the target need the snapshot left to it too (the boot snapshot must hold them)")
	}
	var kinds []string
	for _, k := range FinishKinds {
		if slices.Contains(c.Finish, k) {
			kinds = append(kinds, k)
		}
	}
	return kinds, nil
}

// Prior is the record of a failed run, and its work folder.
type Prior struct {
	Work string
	raw  *pyjson.Object
}

// ReadPrior reads WORK/build.json, the record of the run to go on from.
func ReadPrior(work string) (*Prior, error) {
	data, err := os.ReadFile(filepath.Join(work, "build.json"))
	if err != nil {
		return nil, fmt.Errorf("the run to resume left no record: %w", err)
	}
	v, err := pyjson.Decode(data)
	raw, _ := v.(*pyjson.Object)
	if err != nil || raw == nil || raw.Obj("configuration") == nil {
		return nil, errors.New("the run to resume left a record hao cannot read")
	}
	return &Prior{Work: work, raw: raw}, nil
}

func (p *Prior) steps() []*pyjson.Object {
	var rows []*pyjson.Object
	for _, r := range p.raw.List("steps") {
		if o, ok := r.(*pyjson.Object); ok {
			rows = append(rows, o)
		}
	}
	return rows
}

func complete(row *pyjson.Object) bool { done, _ := row.Get("complete").(bool); return done }

// snapshotRecorded reports whether the failed run recorded its snapshot: build.json's "snapshot", or (a run from before
// that record) its bless --create-snapshot command with status 0.
func (p *Prior) snapshotRecorded() bool {
	if p.raw.Obj("snapshot") != nil {
		return true
	}
	for _, r := range p.raw.List("commands") {
		row, _ := r.(*pyjson.Object)
		argv := row.List("command")
		code, _ := row.Get("returncode").(json.Number)
		if len(argv) > 0 && argv[0] == "bless" && slices.Contains(argv, any("--create-snapshot")) && code.String() == "0" {
			return true
		}
	}
	return false
}

// notCompared are the keys a resumed run may have differently: the work folder, the image (the failed run's is used) and
// the disk's name, which can change between starts. A resumed run finds the failed run's volumes by UUID in the named
// disk's container, and refuses a disk that does not hold them.
var notCompared = []string{"work", "image", "disk", "confirm_disk", "disk_identity"}

// ResumePoint is the layer a failed run resumes at, as its place in Layers, or why it cannot: the configuration must be
// the same (paths compared below the LOCAL folder each run has), every layer before it complete and the layer resumable;
// with AFTER, a layer after the snapshot and the snapshot recorded.
func ResumePoint(c *Config, prior *Prior, after bool) (int, error) {
	if status := prior.raw.Str("status"); status != "failed" {
		return 0, fmt.Errorf("the run to resume did not fail (status %s)", status)
	}
	was := prior.raw.Obj("configuration")
	oldLocal, newLocal := filepath.Dir(was.Str("work")), filepath.Dir(c.Work)
	moved := mapStrings(was, true, func(s string) string { return strings.ReplaceAll(s, oldLocal, newLocal) }).(*pyjson.Object)
	var differ []string
	for _, k := range slices.Sorted(slices.Values(append(c.raw.Keys(), moved.Keys()...))) {
		if !slices.Contains(notCompared, k) && !slices.Contains(differ, k) && !pyjson.Equal(moved.Get(k), c.raw.Get(k)) {
			differ = append(differ, k)
		}
	}
	if len(differ) > 0 {
		return 0, fmt.Errorf("the kit's configuration differs from the failed run's (%s): start from an empty disk", strings.Join(differ, ", "))
	}
	done := map[string]bool{}
	for _, row := range prior.steps() {
		if complete(row) {
			done[row.Str("name")] = true
		}
	}
	start := slices.IndexFunc(Layers, func(l Layer) bool { return !done[l.Name] })
	if start < 0 {
		return 0, errors.New("every step of the failed run completed (it failed in its cleanup): nothing to resume")
	}
	name := Layers[start].Name
	if after {
		if !slices.Contains(afterSnapshot, name) {
			return 0, fmt.Errorf("the failed run stopped in step %s, before its snapshot completed: a run is continued after its "+
				"snapshot only when it stopped in %s", name, strings.Join(afterSnapshot, " or "))
		}
		if !prior.snapshotRecorded() {
			return 0, errors.New(`the failed run completed step snapshot but recorded no snapshot (no "snapshot", no ` +
				"successful bless --create-snapshot): start from an empty disk")
		}
		return start, nil
	}
	if name == "posts" {
		for _, row := range prior.steps() {
			if n := row.Str("name"); strings.HasPrefix(n, "post ") || strings.HasPrefix(n, "overlay ") {
				return 0, fmt.Errorf("the failed run stopped in step posts after %s started, which cannot run again over its own "+
					"partial work: start from an empty disk", n)
			}
		}
	}
	if _, ok := resumable[name]; !ok {
		return 0, fmt.Errorf("the failed run stopped in step %s, which cannot be run again over its own partial work; "+
			"resumable: %s", name, strings.Join(resumableOrder, ", "))
	}
	return start, nil
}

// writeRecord writes WORK/build.json so that the last one written is whole whatever happens: a new file, flushed, put in
// its place, and the folder flushed.
func writeRecord(work string, record *pyjson.Object) error {
	destination, temporary := filepath.Join(work, "build.json"), filepath.Join(work, "build.json.new")
	f, err := os.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(append(pyjson.Dumps(record, 2, false), '\n'))
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := replaceFile(temporary, destination); err != nil {
		return err
	}
	return syncPath(work)
}

// replaceFile is os.Rename; a test lets it fail.
var replaceFile = os.Rename

func syncPath(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// record is build.json for the assembler as it is now.
func (a *assembler) record(status, failure string, cleanup []string) *pyjson.Object {
	c := a.config
	r := pyjson.New().Set("unit", "pipeline").Set("revision", 1).Set("operation", "golden-first-image").
		Set("configuration", c.raw).Set("date", a.started).
		Set("configuration_sha256", sha256Hex(pyjson.Dumps(c.raw, -1, true))).Set("source_sha256", a.build.Source).
		Set("status", status).Set("validation", "BUILD ONLY; boot and complete product acceptance remain untested")
	if a.resumed != nil {
		r.Set("resumed", a.resumed)
	}
	if failure != "" {
		r.Set("error", failure)
	}
	if len(cleanup) > 0 {
		r.Set("cleanup_errors", toList(cleanup))
	}
	volumes := pyjson.New()
	for _, k := range a.deviceOrder {
		volumes.Set(k, a.devices[k])
	}
	steps := make([]any, len(a.steps))
	for i, s := range a.steps {
		steps[i] = s
	}
	commands := make([]any, len(a.cmd.entries))
	for i, e := range a.cmd.entries {
		row := pyjson.New().Set("command", toList(e.Command)).Set("log", e.Log).Set("started", e.Started)
		if e.Code != nil {
			row.Set("seconds", e.Seconds).Set("returncode", *e.Code)
		}
		commands[i] = row
	}
	owners := pyjson.New()
	for _, when := range a.ownersOrder {
		owners.Set(when, a.owners[when])
	}
	r.Set("volumes", volumes).Set("group_uuid", orNull(a.group)).Set("steps", steps).Set("commands", commands).
		Set("owners_fixed", owners).Set("manifests", a.manifests).Set("snapshot", a.snapshotRecord).
		Set("attached_device", orNull(a.target.attached()))
	if t := a.target.record(); t != nil {
		r.Set("target", t)
	}
	if len(a.finish) > 0 { // only a build that left steps to the target records "finish"
		r.Set("finish", a.finishRecord())
	}
	return r
}

func orNull(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// finishRecord is build.json's "finish": what this build left to the target.
func (a *assembler) finishRecord() *pyjson.Object {
	r := pyjson.New().Set("kinds", toList(a.finish)).Set("system_volume", orNull(a.environment["SYSU"])).Set("label", a.config.Name)
	if data, err := os.ReadFile(filepath.Join(a.work, firmlinksFile)); err == nil && slices.Contains(a.finish, "firmlinks") {
		// the links that were checked and not set: the target's finish sets them
		links := []any{}
		for line := range strings.SplitSeq(string(data), "\n") {
			if line != "" {
				links = append(links, toList(strings.Split(line, "\t")))
			}
		}
		r.Set("firmlinks", links)
	}
	return r
}

// firmlinksFile is where golden-finalize lists the firmlinks it left to the target, in the work folder.
const firmlinksFile = "finish-firmlinks.tsv"

// snapshotState is the System volume's snapshots ([name, UUID, XID]) and seal as diskutil reports them: build.json's
// "snapshot", which a run that goes on after the snapshot must find again.
func (a *assembler) snapshotState(ctx context.Context) (*pyjson.Object, error) {
	listed, err := a.cmd.plist(ctx, "diskutil", "apfs", "listSnapshots", "-plist", a.devices["system"])
	if err != nil {
		return nil, err
	}
	var rows []string
	byRow := map[string][]any{}
	for _, s := range listed.List("Snapshots") {
		d := engine.AsDict(s)
		row := []any{plistJSON(d["SnapshotName"]), plistJSON(d["SnapshotUUID"]), plistJSON(d["SnapshotXID"])}
		key := string(pyjson.Dumps(row, -1, false))
		rows, byRow[key] = append(rows, key), row
	}
	slices.Sort(rows)
	snapshots := []any{}
	for _, k := range rows {
		snapshots = append(snapshots, byRow[k])
	}
	info, err := a.cmd.plist(ctx, "diskutil", "info", "-plist", a.devices["system"])
	if err != nil {
		return nil, err
	}
	return pyjson.New().Set("volume_uuid", orNull(a.environment["SYSU"])).Set("snapshots", snapshots).Set("sealed", plistJSON(info["Sealed"])), nil
}

// plistJSON is a property list's value as JSON has it.
func plistJSON(v any) any {
	switch t := v.(type) {
	case int64:
		return json.Number(strconv.FormatInt(t, 10))
	case string, bool, nil:
		return t
	}
	return fmt.Sprint(v)
}

// checkSnapshot is for a run that goes on after the snapshot: the System's snapshots are the ones the failed run recorded
// and it kept its seal; for a run from before that record, its bless --create-snapshot succeeded and the System has a
// snapshot. It says how it knows.
func (a *assembler) checkSnapshot(ctx context.Context, prior *Prior) (string, error) {
	now, err := a.snapshotState(ctx)
	if err != nil {
		return "", err
	}
	recorded := prior.raw.Obj("snapshot")
	how := "the snapshots and seal the failed run recorded"
	switch {
	case now.Str("sealed") == "Broken":
		return "", errors.New("the System volume's seal is broken (diskutil Sealed: Broken)")
	case recorded == nil:
		if len(now.List("snapshots")) == 0 {
			return "", errors.New("the System volume has no snapshot: not the disk of the failed run's snapshot")
		}
		how = fmt.Sprintf("unrecorded by the failed run; its bless --create-snapshot succeeded and the System has %d", len(now.List("snapshots")))
	case !pyjson.Equal(now.Get("volume_uuid"), recorded.Get("volume_uuid")) || !pyjson.Equal(now.Get("snapshots"), recorded.Get("snapshots")) ||
		(recorded.Str("sealed") == "Yes" && now.Str("sealed") != "Yes"):
		return "", fmt.Errorf("the System volume's snapshots are not the ones the failed run recorded: recorded %s, found %s",
			pyjson.Dumps(recorded, -1, false), pyjson.Dumps(now, -1, false))
	}
	a.snapshotRecord = now
	a.cmd.say("System snapshot checked: " + how)
	return how, nil
}

// mapStrings changes every string of V, keys too when KEYS, with FN.
func mapStrings(v any, keys bool, fn func(string) string) any {
	switch t := v.(type) {
	case *pyjson.Object:
		if t == nil {
			return v
		}
		o := pyjson.New()
		for k, x := range t.All() {
			if keys {
				k = fn(k)
			}
			o.Set(k, mapStrings(x, keys, fn))
		}
		return o
	case []any:
		a := make([]any, len(t))
		for i, x := range t {
			a[i] = mapStrings(x, keys, fn)
		}
		return a
	case string:
		return fn(t)
	}
	return v
}
