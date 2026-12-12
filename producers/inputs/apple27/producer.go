package apple27

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/producer"
)

// Producers returns the pure stamped B2 Producer for macOS 27 IPSW extraction.
func Producers() []producer.Producer {
	return []producer.Producer{
		producer.NewFunc(producer.Spec{
			Name:    producer.OpDonorApple27,
			Family:  "inputs",
			Package: "producers/inputs/apple27",
			Pure:    true,
			Reads:   []string{"ipsw", "tool", "dmg"},
			Writes:  []string{"row"},
			Rows:    []string{"golden_gate_userspace", "golden_gate_basesystem", "golden_gate_installer_art", "darwin27_kernel"},
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			if req.StageDir == "" {
				return producer.Result{}, errors.New("donor.apple27: private StageDir is required")
			}
			s, ok := req.Settings.(producer.Apple27Settings)
			if !ok {
				return producer.Result{}, fmt.Errorf("donor.apple27: expected Apple27Settings, got %T", req.Settings)
			}
			switch s.Action {
			case "installer_art", "kernel":
				dmgView := req.Views["dmg"]
				if dmgView == nil || dmgView.Root() == nil {
					return producer.Result{}, fmt.Errorf("donor.apple27(%s): read-only dmg view is required", s.Action)
				}
				outFile := s.OutFile
				if outFile == "" {
					if s.Action == "installer_art" {
						outFile = "installer-art.tar"
					} else {
						outFile = "kernel"
					}
				}
				dst := filepath.Join(req.StageDir, filepath.FromSlash(outFile))
				var err error
				if s.Action == "installer_art" {
					err = InstallerArtFromRoot(ctx, req.Report, dmgView.Root(), dst, Pin(s.Pin))
				} else {
					err = KernelFromRoot(ctx, req.Report, dmgView.Root(), dst, Pin(s.Pin))
				}
				if err != nil {
					return producer.Result{}, err
				}
				st, err := os.Stat(dst)
				if err != nil {
					return producer.Result{}, err
				}
				return producer.Result{
					Artifacts: []artifact.Artifact{{
						Name:   filepath.ToSlash(outFile),
						Kind:   artifact.ArtifactBlob,
						Scope:  artifact.ScopeFile,
						Digest: artifact.Digest(s.Pin.SHA256),
						Size:   st.Size(),
						Path:   filepath.ToSlash(outFile),
					}},
				}, nil
			case "userspace", "basesystem":
				ipswView, toolView := req.Views["ipsw"], req.Views["tool"]
				if ipswView == nil || ipswView.Root() == nil || toolView == nil || toolView.Root() == nil {
					return producer.Result{}, fmt.Errorf("donor.apple27(%s): read-only ipsw and tool views are required", s.Action)
				}
				workDir, err := os.MkdirTemp("", "apple27-tool-")
				if err != nil {
					return producer.Result{}, err
				}
				defer os.RemoveAll(workDir)
				m := New(Config{
					IPSW:    filepath.Join(ipswView.Root().Name(), filepath.FromSlash(s.IPSWFile)),
					IPSWPin: Pin(s.IPSWPin),
					Tool:    filepath.Join(toolView.Root().Name(), filepath.FromSlash(s.ToolFile)),
					ToolPin: Pin(s.ToolPin),
					Work:    workDir,
					Commit:  s.Commit,
				})
				defer m.Close()
				if s.Action == "userspace" {
					if err := m.Userspace(ctx, req.Report, req.StageDir, Pin(s.Pin)); err != nil {
						return producer.Result{}, err
					}
					return producer.Result{
						Artifacts: []artifact.Artifact{{
							Name:   "golden_gate_userspace",
							Kind:   artifact.ArtifactBlob,
							Scope:  artifact.ScopeSlice,
							Digest: artifact.Digest(s.Pin.SHA256),
							Path:   ".",
						}},
					}, nil
				}
				outFile := s.OutFile
				if outFile == "" {
					outFile = "BaseSystem.dmg"
				}
				dst := filepath.Join(req.StageDir, filepath.FromSlash(outFile))
				if err := m.BaseSystem(ctx, req.Report, dst, Pin(s.Pin)); err != nil {
					return producer.Result{}, err
				}
				st, err := os.Stat(dst)
				if err != nil {
					return producer.Result{}, err
				}
				return producer.Result{
					Artifacts: []artifact.Artifact{{
						Name:   filepath.ToSlash(outFile),
						Kind:   artifact.ArtifactBlob,
						Scope:  artifact.ScopeFile,
						Digest: artifact.Digest(s.Pin.SHA256),
						Size:   st.Size(),
						Path:   filepath.ToSlash(outFile),
					}},
				}, nil
			default:
				return producer.Result{}, fmt.Errorf("donor.apple27: unknown action %q", s.Action)
			}
		}),
	}
}
