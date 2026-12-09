// Package compilerservice makes the one file of the row metal_compiler_compat that a release publishes without it: the
// legacy MTLCompilerService of OCLP's Metal (row oclp_hardware) with a load command for hao's compiler compatibility
// library, so that it repairs every shader the HD 4000's compiler is given, signed ad hoc with the service's
// identifier, entitlements and flags, and its Info.plist and CodeResources bound again. The row's build.json pins
// what it is made from and what it must be (src/metal/live-text/on-mac compiler-service).
package compilerservice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/apple27"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/codesig"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/place"
)

// Row is the row the step completes.
const Row = "metal_compiler_compat"

const (
	service = "System/Library/Frameworks/Metal.framework/Versions/A/XPCServices/MTLCompilerService.xpc/Contents/MacOS/MTLCompilerService"
	library = "/System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/3802/Libraries/libhaoMetalCompilerCompat.dylib"
	what    = "the Metal compiler service"
)

// The service's files as the row's build.json names its inputs, and where they are in its bundle's Contents.
var inputs = [][2]string{{"service/MTLCompilerService", "MacOS/MTLCompilerService"}, {"service/Info.plist", "Info.plist"},
	{"service/CodeResources", "_CodeSignature/CodeResources"}}

// Config is what the row is completed from.
type Config struct {
	Tree *place.Tree // where the row is and what it must be
	OCLP string      // the row oclp_hardware: OCLP's payload, the service among it
	Work string      // a folder of this user's on the row's volume
}

// Make completes the row, or keeps it when it is whole. The service takes its place only when it is what the row's
// build.json pins.
func Make(ctx context.Context, rep *work.Report, c Config) (err error) {
	defer func() {
		var s *work.Stop
		if err != nil && ctx.Err() != nil {
			err = context.Cause(ctx)
		} else if err != nil && !errors.As(err, &s) {
			err = apple27.Failed(what+" could not be made", err)
		}
	}()
	row, ok := c.Tree.Find(Row)
	if !ok {
		return fmt.Errorf("hao's files have no row %s", Row)
	}
	if row.Check(ctx, nil) == nil {
		rep.Keep()
		return nil
	}
	var record struct{ Inputs, Files map[string]string }
	b, err := os.ReadFile(filepath.Join(row.Path, "build.json"))
	if err == nil {
		err = json.Unmarshal(b, &record)
	}
	if err != nil {
		return err
	}
	rep.Item(path.Base(service))
	found, err := filepath.Glob(filepath.Join(c.OCLP, "payload", "*", path.Dir(path.Dir(service))))
	if err != nil || len(found) != 1 {
		return errors.Join(err, fmt.Errorf("%s: %d copies of the service, not one", c.OCLP, len(found)))
	}
	var files [3][]byte
	for i, in := range inputs {
		if files[i], err = os.ReadFile(filepath.Join(found[0], in[1])); err != nil {
			return err
		}
		if got := work.SHA256(files[i]); got != record.Inputs[in[0]] {
			return &work.Stop{What: what + " cannot be made from this OCLP", Why: in[1] + " is not the file this release was made from",
				Left: "nothing was put in place", Do: []string{"Start again: hao makes OCLP's part again when it is not the right one."},
				Err: fmt.Errorf("%s: sha256 %s, the row records %s", filepath.Join(found[0], in[1]), got, record.Inputs[in[0]])}
		}
	}
	signed, err := sign(ctx, c.Work, files)
	if err != nil {
		return err
	}
	if got := work.SHA256(signed); got != record.Files[service] {
		return &work.Stop{What: what + " did not come out as this release expects", Why: "the checksum is different", Left: "nothing was put in place",
			Do: []string{"Start again. If it happens again, send a report: it is a fault in hao."}, Err: fmt.Errorf("made %s, the row records %q", got, record.Files[service])}
	}
	made, err := os.CreateTemp(c.Work, "service-")
	if err == nil {
		defer os.Remove(made.Name())
		_, err = made.Write(signed)
		err = errors.Join(err, made.Chmod(0o755), made.Close())
	}
	if err == nil {
		err = row.Complete(filepath.Join("replace", service), made.Name())
	}
	if err == nil {
		rep.Note("made, signed and checked")
	}
	return err
}

// sign is the service with the library's load command, signed ad hoc by codesign in a bundle of the service's files as
// they are (codesign makes a new resource seal for the bundle: the service's own two files are bound again instead), and
// its signature's reserved space made the same whichever macOS signed it.
func sign(ctx context.Context, tmp string, files [3][]byte) ([]byte, error) {
	changed, err := codesig.AddDylib(files[0], codesig.LCLoadDylib, library, 0, 0, 0)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(tmp, "service-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	contents := filepath.Join(dir, "MTLCompilerService.xpc", "Contents")
	for i, in := range inputs {
		b := files[i]
		if i == 0 {
			b = changed
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(contents, in[1])), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(contents, in[1]), b, 0o644); err != nil {
			return nil, err
		}
	}
	executable := filepath.Join(contents, inputs[0][1])
	if err := codesig.Codesign(ctx, "-f", "-s", "-", "--preserve-metadata=identifier,entitlements,flags,runtime", executable); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(executable)
	if err == nil {
		b, err = codesig.Reserve(b)
	}
	if err != nil {
		return nil, err
	}
	return codesig.BindSpecialSlots(b, map[uint32][]byte{1: files[1], 3: files[2]})
}
