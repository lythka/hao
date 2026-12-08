package recipe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

// pythonEdits is the stand-in for work/patch in the proof: it gives a path's edit specs to the Python edit engine
// (proof/edits.py), which applies and signs them as pipeline/materialize.py does.
type pythonEdits struct {
	top, python, store, tmp string

	mu      sync.Mutex
	changes []string // the paths that went through it
	specs   int
}

func (p *pythonEdits) Apply(ctx context.Context, c Change, w io.Writer) error {
	p.mu.Lock()
	p.changes = append(p.changes, c.Path)
	p.specs += len(c.Specs)
	p.mu.Unlock()
	dir, err := os.MkdirTemp(p.tmp, "edit-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	input := make([]byte, c.Size)
	if _, err := c.Input.ReadAt(input, 0); err != nil && err != io.EOF {
		return err
	}
	job := map[string]any{"top": p.top, "store": p.store, "input": filepath.Join(dir, "input"), "out": filepath.Join(dir, "out")}
	if err := os.WriteFile(filepath.Join(dir, "input"), input, 0o600); err != nil {
		return err
	}
	var files []string
	var from map[string]string
	for _, s := range c.Specs {
		files = append(files, s.File)
		var spec struct {
			Sign *struct {
				From map[string]string `json:"entitlements_from"`
			} `json:"sign"`
		}
		b, err := os.ReadFile(s.File)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(b, &spec); err != nil {
			return err
		}
		if spec.Sign != nil { // the last spec that signs decides
			from = spec.Sign.From
		}
	}
	job["specs"] = files
	if from != nil {
		b, err := c.File(FileRef{Kind: from["kind"], Path: from["path"], Row: from["row"], Source: from["source"]})
		if err != nil {
			return err
		}
		job["entitlements"] = filepath.Join(dir, "entitlements-source")
		if err := os.WriteFile(filepath.Join(dir, "entitlements-source"), b, 0o600); err != nil {
			return err
		}
	}
	b, _ := json.Marshal(job)
	if err := os.WriteFile(filepath.Join(dir, "job.json"), b, 0o600); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, p.python, "-I", filepath.Join(p.top, "src/installer/hao-tui/work/recipe/proof/edits.py"), filepath.Join(dir, "job.json"))
	var said bytes.Buffer
	cmd.Stderr = &said
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 3 {
			return errors.New(strings.TrimSpace(said.String()))
		}
		return errors.New("the Python edit engine failed: " + err.Error() + ": " + said.String())
	}
	out, err := os.ReadFile(filepath.Join(dir, "out"))
	if err != nil {
		return err
	}
	_, err = w.Write(out)
	return err
}
