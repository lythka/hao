package assemble

import "path/filepath"

func (a *assembler) writeDeltas() error {
	if a.deltas == nil || a.work == "" {
		return nil
	}
	a.stepMu.Lock()
	defer a.stepMu.Unlock()
	if len(a.deltas.Parts()) == 0 {
		return nil
	}
	_, err := a.deltas.WriteAll(filepath.Join(a.work, "deltas"))
	return err
}
