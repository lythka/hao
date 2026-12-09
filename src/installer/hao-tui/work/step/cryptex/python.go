package cryptex

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/step/cryptex/cachefix"
)

// The recipe programs the userspace step still starts. Each is behind one function here, started with the kit's
// Python as cryptex.py starts or imports it, with the same arguments; its Go version takes the function's place.

// answer marks the line a started program gives its result on; anything before it is the program's own output.
const answer = "hao-step-answer "

// python starts CODE with the recipe's folder first on its module path and returns the JSON it answers with.
func (t *Tools) python(ctx context.Context, recipe, code string, args ...string) (any, error) {
	if t.Kit == nil || t.Python == "" {
		return nil, errors.New("the kit's Python is not known")
	}
	head := "import json, sys\nfrom pathlib import Path\nsys.path.insert(0, sys.argv[1])\n" +
		"def answer(value):\n    print('" + answer + "' + json.dumps(value), flush=True)\n"
	out, err := t.Kit(ctx, append([]string{t.Python, "-I", "-B", "-c", head + code, recipe}, args...)...)
	if err != nil {
		return nil, err
	}
	for line := range bytes.Lines(out) {
		if rest, ok := bytes.CutPrefix(line, []byte(answer)); ok {
			return pyjson.Decode(bytes.TrimSpace(rest))
		}
		if text := strings.TrimSpace(string(line)); text != "" {
			t.say("%s", text)
		}
	}
	return nil, errors.New("the recipe's program gave no answer")
}

// stubEntries is the number of programs of cryptex NAME (App, OS) the hao payload HAO has launchers for
// (cryptex_stubs.py entries).
func (t *Tools) stubEntries(ctx context.Context, recipe, hao, name string) (int64, error) {
	v, err := t.python(ctx, recipe, "import cryptex_stubs\nanswer(len(cryptex_stubs.entries(sys.argv[2], sys.argv[3])))\n", hao, name)
	if err != nil {
		return 0, err
	}
	n, ok := v.(interface{ Int64() (int64, error) })
	if !ok {
		return 0, errors.New("the launcher count is no number")
	}
	return n.Int64()
}

// embedStubs gives each arm64-only program of cryptex NAME, mounted writable at MOUNT, the launcher slice the hao
// payload HAO has for it, and returns the record (cryptex_stubs.py embed, which runs the payload's own installer
// code and checks every hash; it stops unless every listed program got its launcher).
func (t *Tools) embedStubs(ctx context.Context, recipe, hao, name, mount string) (*pyjson.Object, error) {
	v, err := t.python(ctx, recipe, "import cryptex_stubs\nanswer(cryptex_stubs.embed(sys.argv[2], sys.argv[3], sys.argv[4]))\n", hao, name, mount)
	if err != nil {
		return nil, err
	}
	record, ok := v.(*pyjson.Object)
	if !ok {
		return nil, errors.New("the launchers' record is no object")
	}
	return record, nil
}

// carrierPlan is the code identity carrier's edits for the x86_64 family in DYLD and its record
// (codeid_carrier.py plan_cache_family with the row codeid_carrier in CARRIER). The script decides which re-signed
// programs macOS treats as Apple's; it is started unchanged.
func (t *Tools) carrierPlan(ctx context.Context, recipe, dyld, carrier string) (*cachefix.Plan, any, error) {
	v, err := t.python(ctx, recipe, "from codeid_carrier import plan_cache_family\n"+
		"plan, record = plan_cache_family(Path(sys.argv[2]), Path(sys.argv[3]))\n"+
		"answer(dict(plan=[[str(p), [[o, b.hex(), a.hex(), r] for o, b, a, r in c]] for p, c in plan.items()], record=record))\n", dyld, carrier)
	if err != nil {
		return nil, nil, err
	}
	o, ok := v.(*pyjson.Object)
	if !ok {
		return nil, nil, errors.New("the carrier's answer is no object")
	}
	plan, err := decodePlan(o.List("plan"), dyld)
	return plan, o.Get("record"), err
}

// toolPlan starts one of the cache repair tools make.sh copies into the recipe (build/NAME/NAME) and reads the plan
// it prints: {file: [[offset, before, after, reason]]}, the file a path or a name in DYLD.
func (t *Tools) toolPlan(ctx context.Context, dyld string, argv ...string) (*cachefix.Plan, error) {
	if t.Kit == nil || t.Python == "" {
		return nil, errors.New("the kit's Python is not known")
	}
	out, err := t.Kit(ctx, append([]string{t.Python, "-I"}, argv...)...)
	if err != nil {
		return nil, err
	}
	v, err := pyjson.Decode(out)
	if err != nil {
		return nil, fmt.Errorf("%s: its plan is no JSON: %w", filepath.Base(argv[0]), err)
	}
	o, ok := v.(*pyjson.Object)
	if !ok {
		return nil, fmt.Errorf("%s: its plan is no object", filepath.Base(argv[0]))
	}
	var rows []any
	for _, k := range o.Keys() {
		rows = append(rows, []any{k, o.Get(k)})
	}
	return decodePlan(rows, dyld)
}

// decodePlan reads [[file, [[offset, before, after, reason]]]]. A file outside DYLD is refused: its edits would be
// planned and never made.
func decodePlan(rows []any, dyld string) (*cachefix.Plan, error) {
	plan := &cachefix.Plan{}
	bad := errors.New("a recipe program's plan has another form than {file: [[offset, before, after, reason]]}")
	for _, r := range rows {
		row, _ := r.([]any)
		if len(row) != 2 {
			return nil, bad
		}
		name, _ := row[0].(string)
		if filepath.IsAbs(name) {
			if filepath.Dir(name) != filepath.Clean(dyld) {
				return nil, fmt.Errorf("a recipe program plans edits of %s, which is not in %s", name, dyld)
			}
			name = filepath.Base(name)
		}
		edits, ok := row[1].([]any)
		if name == "" || strings.Contains(name, "/") || !ok {
			return nil, bad
		}
		plan.Add(name)
		for _, e := range edits {
			f, _ := e.([]any)
			if len(f) != 4 {
				return nil, bad
			}
			offset, ok := f[0].(interface{ Int64() (int64, error) })
			before, _ := f[1].(string)
			after, _ := f[2].(string)
			reason, _ := f[3].(string)
			if !ok {
				return nil, bad
			}
			at, err := offset.Int64()
			b, err1 := hex.DecodeString(before)
			a, err2 := hex.DecodeString(after)
			if err != nil || err1 != nil || err2 != nil {
				return nil, bad
			}
			plan.Add(name, cachefix.Edit{Offset: at, Before: b, After: a, Reason: reason})
		}
	}
	return plan, nil
}

// reasons is a plan as the record keeps it: {file: [reason]}.
func reasons(p *cachefix.Plan) *pyjson.Object {
	o := pyjson.New()
	for _, name := range p.Names() {
		list := []any{}
		for _, e := range p.Edits(name) {
			list = append(list, e.Reason)
		}
		o.Set(name, list)
	}
	return o
}
