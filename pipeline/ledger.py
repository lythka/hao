#!/usr/bin/env python3.14
"""ledger: every file the recipes of a set declare, as one origin + ordered writes, and the chains it refuses.

  ledger.py SET TARGET BUILD [--json]          SET = pipeline/sets/SET.txt, TARGET = pipeline/targets/NAME.json
  ledger.py --check                            every profile with its assemblies' target and builds; problems only
  ledger.py --write-expected                   record every profile's chains in pipeline/ledger-expected.json (review it)

Layers, lowest first: Golden Gate's own System ("apple"), the Tahoe donor roots (src/host-tools/tahoe-donors/recipes/
intel-donors.json, "tahoe"), OCLP's hardware overlay for the target (src/host-tools/oclp-hardware/profiles/TARGET.json, and
the EFI partition, "oclp"), then the recipes the set applies, in set order, each through patch.json "files".

A "files" entry with "layer" says which recipe answers for a file one of those layers installs: it is that file's base
(base "recipe"), not a write of the recipe.

For each declared path the ledger finds the file's base (the layer that supplies it) and lists every recipe write:
"origin" (the recipe installs the whole file) or "edits" (an edit spec, src/host-tools/edit-engine). It refuses, unless the
path is listed with the same writers in pipeline/ledger-expected.json:
  chain        a recipe edits a file another recipe wrote or edited (patch over patch)
  two-origins  two recipes install the whole file
  dead-edits   a recipe installs the whole file over another recipe's edits, so those edits are lost
  superseded   a recipe installs the whole file over a file OCLP installs itself (OCLP's write is wasted)
  inside-tree  a recipe writes a file inside a folder another recipe declares whole ("tree": true)
and always refuses an edit spec whose origin kind is not the kind of the file it edits. A recipe that edits a file
inside its own tree edits what that tree installed (no chain). An expected entry that no longer matches is refused
too, so the list only ever shrinks as chains are collapsed.

pipeline/ledger-expected.json is {"chains": {PATH: [{"chain", "writers"}, ...]}}, one list for every set: a chain is
expected by what it is (its path, kind and writers), not by the set it was first seen in, so any set that applies
the same recipes passes with the same entries. A path has one entry for each different chain the sets have on it (the
stock and the rebuilt cache, each target's OpenCore recipe). PATH may be a pattern (fnmatch) where a file's name holds a
build's identity (a cache UUID). An entry applies to a set when the set applies every recipe it names; only then can it
be stale. Every entry must be some profile's chain (--check and the tests).
"""
import fnmatch
import glob
import json
import os
import runpy
import sys

TOP = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
EXPECTED = os.path.join(TOP, 'pipeline', 'ledger-expected.json')


def read_json(path):
    with open(path) as f:
        return json.load(f)


def layers(target):
    """(oclp entries [(destination, operation, patchset)], tahoe roots [path]) for TARGET (a targets/*.json path)."""
    profile = runpy.run_path(os.path.join(TOP, 'pipeline', 'patches.py'))['oclp_profile'](target)
    oclp = []
    if os.path.isfile(profile):
        for e in read_json(profile).get('entries', []):
            oclp.append((e['destination'].lstrip('/'), e['operation'], e['patch']))
    donors = read_json(os.path.join(TOP, 'src', 'host-tools', 'tahoe-donors', 'recipes', 'intel-donors.json'))
    tahoe = list(donors.get('system_roots', [])) + list(donors.get('extensions_roots', []))
    return oclp, tahoe


def under(path, root):
    return path == root or path.startswith(root.rstrip('/') + '/')


def base_of(path, oclp, tahoe):
    """(kind, detail) of the layer that supplies PATH before any recipe."""
    if under(path, 'EFI') or under(path, '<ESP>'):      # "<ESP>/...": the EFI partition outside its EFI folder
        return 'oclp', 'EFI partition (OpenCore)'
    hit = None
    for dest, op, patchset in oclp:                      # later patch sets win, as OCLP applies them in order
        if under(path, dest):                            # an overwrite may name a whole bundle, a merge a tree
            exact = op == 'Overwrite System Volume' and path == dest
            hit = ('oclp', '%s (%s)' % (patchset, 'overwrite' if exact else 'overwrite of ' + dest if
                                        op.startswith('Overwrite') else 'merge of ' + dest))
    if hit:
        return hit
    if any(under(path, r) for r in tahoe):
        return 'tahoe', 'Tahoe donor root'
    return 'apple', 'Golden Gate'


def build(setfile, target, build_name, root=os.path.join(TOP, 'patches'), layer_data=None):
    # BUILD_NAME: the donor build, or OS/DONOR (26B131/25G342) so plan checks recipes' requires.os too
    """{path: entry} for every path the applied recipes declare, in set order. LAYER_DATA (oclp entries, tahoe
    roots) replaces the target's own, for tests."""
    patches = runpy.run_path(os.path.join(TOP, 'pipeline', 'patches.py'))
    spec_mod = patches['edit_spec']()
    oclp, tahoe = layer_data if layer_data is not None else layers(target)
    applied = [name for _, name, _ in patches['plan'](setfile, target, build_name, root=root, locks=None)]
    ledger = {}
    recipes = [(name, read_json(os.path.join(root, name, 'patch.json'))) for name in applied]
    layered = [(f['path'], bool(f.get('tree')), name) for name, p in recipes for f in p.get('files', [])
               if f.get('layer') in patches['BEFORE_RECIPES_LAYERS']]
    for name, p in recipes:
        for f in p.get('files', []):
            if f.get('layer'):                       # a layer before the recipes installs it: a base, not a write
                continue
            path = f['path']
            e = ledger.get(path)
            if e is None:
                kind, detail = base_of(path, oclp, tahoe)
                e = ledger[path] = {'path': path, 'base': {'kind': kind, 'detail': detail}, 'writers': [],
                                    'problems': [], 'chain': None}
                owner = next((n for p_, tree, n in layered if path == p_ or (tree and under(path, p_))), None)
                if owner:
                    e['base']['recipe'] = owner
            if 'edits' in f or 'changes' in f:
                raw_specs = f['edits'] if 'edits' in f else f['changes']
                spec_files = [raw_specs] if isinstance(raw_specs, str) else list(raw_specs)
                ids, signed, origin_kind = [], False, None
                for rel in spec_files:
                    spec = spec_mod['load'](os.path.join(root, name, rel))
                    spec_ids = [x['id'] for x in spec.get('edits', [])]
                    if not spec_ids and spec.get('kind') == 'late' and isinstance(spec.get('late'), dict):
                        spec_ids = [spec['late'].get('name', 'late')]
                    ids.extend(spec_ids)
                    signed = signed or bool(spec.get('sign'))
                    if origin_kind is None:
                        origin_kind = spec['origin']['kind']
                e['writers'].append({'recipe': name, 'action': 'edits', 'spec': spec_files[0],
                                     'specs': spec_files, 'edits': ids, 'sign': signed,
                                     'origin_kind': origin_kind, 'install': f.get('install'), 'source': f.get('source'),
                                     'input': f.get('input'), 'after': f.get('after'),
                                     'content': f.get('content'), 'reason': f.get('reason')})
            else:
                e['writers'].append({'recipe': name, 'action': 'origin', 'origin': f['origin'],
                                     'tree': bool(f.get('tree')), 'install': f.get('install'), 'source': f.get('source'),
                                     'unpack': bool(f.get('unpack')), 'exclude': f.get('exclude'), 'after': f.get('after'), 'content': f.get('content'), 'reason': f.get('reason')})
    tree_writers = [(p, w) for p, e in ledger.items() for w in e['writers'] if w.get('tree')]
    for path, e in ledger.items():
        first = e['writers'][0]['recipe']             # a recipe editing a file of its own tree edits the tree's file
        own = next(((t, w) for t, w in tree_writers if w['recipe'] == first and path != t and under(path, t)), None)
        classify(e, oclp, own_tree=own)
    trees = [(p, w['recipe']) for p, w in tree_writers]
    for path, e in ledger.items():                     # another recipe's file inside a recipe's whole tree
        for tree, owner in trees:
            if path != tree and under(path, tree) and any(w['recipe'] != owner for w in e['writers']):
                e['inside_tree'] = {'tree': tree, 'recipe': owner}
                e['chain'] = ','.join(sorted(set(filter(None, (e['chain'] or '').split(','))) | {'inside-tree'}))
    return ledger


def classify(e, oclp, own_tree=None):
    """Set e['chain'] (the kind of multi-writer pattern, or None) and e['problems'] (always refused). OWN_TREE
    (tree path, its writer): the file is inside a tree its first writer installs whole, so that recipe wrote it
    first (e['own_tree'] says where the materialiser finds those bytes)."""
    writers, base = e['writers'], e['base']
    kinds = []
    current = None                                   # the recipe that last wrote the whole file or edited it
    current_kind = base['kind']                      # what the file is, for an edit spec's origin
    if own_tree:
        tree, tw = own_tree
        e['own_tree'] = {'tree': tree, 'recipe': tw['recipe'], 'row': tw['origin'].get('row'), 'source': tw.get('source')}
        if tw.get('unpack'):                         # an archive the recipe unpacks: its member, as tar -x leaves it
            e['own_tree'].update(unpack=True, install=tw.get('install'), exclude=tw.get('exclude'))
        current, current_kind = tw['recipe'], 'hao'
    edited_by_other = False
    for w in writers:
        if w['action'] == 'edits':
            if current is not None and current != w['recipe']:
                kinds.append('chain')
                if w['origin_kind'] not in (current_kind, 'hao'):
                    e['problems'].append('%s: spec origin %s, but the file is %s from %s' % (
                        w['recipe'], w['origin_kind'], current_kind, current))
            elif current is None and w.get('input') and w['input'].get('row'):
                if w['input']['kind'] != w['origin_kind']:
                    e['problems'].append('%s: spec origin %s, but its input row is %s' % (
                        w['recipe'], w['origin_kind'], w['input']['kind']))
                if base['kind'] == 'oclp':                 # our file in place of one OCLP installs
                    kinds.append('superseded')
            elif current is None and w['origin_kind'] != current_kind and not (
                    w['origin_kind'] == 'hao' and current_kind == 'apple'):
                e['problems'].append('%s: spec origin %s, but %s comes from %s (%s)' % (
                    w['recipe'], w['origin_kind'], e['path'], current_kind, base['detail']))
            edited_by_other = edited_by_other or (current is not None and current != w['recipe'])
            current = w['recipe']
        else:
            if current is not None and current != w['recipe']:
                previous_edits = any(x['action'] == 'edits' and x['recipe'] != w['recipe'] for x in writers[:writers.index(w)])
                kinds.append('dead-edits' if previous_edits else 'two-origins')
            elif current is None and base['kind'] == 'oclp' and base['detail'].endswith('(overwrite)'):
                kinds.append('superseded')
            current, current_kind = w['recipe'], 'hao'
    signs = sum(1 for w in writers if w['action'] == 'edits' and w['sign'])
    e['signs'] = signs
    e['chain'] = ','.join(sorted(set(kinds))) or None


def writer_names(e):
    tree = ['%s (tree %s)' % (e['inside_tree']['recipe'], e['inside_tree']['tree'])] if e.get('inside_tree') else []
    return [e['base']['kind']] + tree + [w['recipe'] for w in e['writers']]


def named_recipes(writers):
    """The recipes an expected entry's writer list names (not the base layer; a tree owner by its name)."""
    return {w.split(' (tree ', 1)[0] for w in writers[1:]}


def applies(want, ledger):
    """Whether the expected entry WANT ({"chain", "writers"}) is about this ledger's set: it applies every recipe
    the entry names."""
    applied = {w['recipe'] for e in ledger.values() for w in e['writers']}
    return named_recipes(want.get('writers', [])) <= applied


def dev_recipes(packs_dir=os.path.join(TOP, 'packs')):
    """Recipes of opt-in packs (pack dev, dev trials): bench images only."""
    out = set()
    defs = runpy.run_path(os.path.join(TOP, 'pipeline', 'patches.py'))['load_packs'](packs_dir)
    for p in defs.values():       # each recipe declares its pack (docs/layout.md); load_packs collects them
        if p.get('opt_in'):
            out.update(p.get('recipes', []))
    return out


def entries_for(path, expected):
    """EXPECTED's entries ({path or pattern: [{"chain", "writers"}]}) for PATH."""
    return [w for p, wants in expected.items() if p == path or ('*' in p and fnmatch.fnmatchcase(path, p)) for w in wants]


def expected_entry(e, wants, dev):
    """The entry of WANTS the ledger entry E's chain is, or None: a dev set's chain may end in writers of opt-in packs
    (DEV); it is then an expected chain plus those, e.g. dev-diagnostics after the end-user writers of config.plist."""
    names = writer_names(e)
    while True:
        for want in wants:
            if want == {'chain': e['chain'], 'writers': names}:
                return want
        if not names or names[-1] not in dev:
            return None
        names = names[:-1]


def lint(ledger, expected, dev=None):
    """Problems: refused chains not in EXPECTED ({path: [{"chain", "writers"}]}, shared by every set), stale expected
    entries (only those whose recipes this set all applies), and every entry's own problems. DEV (default
    dev_recipes()): expected_entry."""
    dev = dev_recipes() if dev is None else set(dev)
    bad = []
    for path, e in sorted(ledger.items()):
        bad += ['%s: %s' % (path, p) for p in e['problems']]
        wants = entries_for(path, expected)
        if e['chain'] and not expected_entry(e, wants, dev):
            bad.append('%s: %s by %s is not in ledger-expected.json%s' % (
                path, e['chain'], ' -> '.join(writer_names(e)), ' (expected %s)' % json.dumps(wants) if wants else ''))
    chained = [p for p, e in ledger.items() if e['chain']]
    for path, wants in sorted(expected.items()):
        for want in wants:
            if applies(want, ledger) and not any(p == path or fnmatch.fnmatchcase(p, path) for p in chained):
                bad.append('%s: listed in ledger-expected.json but no longer a chain: remove it' % path)
    return bad


def profile_ledgers(profiles=None, assemblies=None):
    """{profile: ledger} of every pipeline/profiles file, with the target and builds of an assembly that builds it."""
    profiles = profiles or os.path.join(TOP, 'pipeline', 'profiles')
    assemblies = assemblies or os.path.join(TOP, 'pipeline', 'assemblies')
    out = {}
    for f in sorted(glob.glob(os.path.join(assemblies, '*.json'))):
        a = read_json(f)
        name = a.get('patch_set')
        if name in out or not os.path.isfile(os.path.join(profiles, '%s.json' % name)):
            continue
        out[name] = build(os.path.join(TOP, 'pipeline', 'sets', name + '.txt'),
                          os.path.join(TOP, 'pipeline', 'targets', a['target'] + '.json'),
                          '%s/%s' % (a['golden_build'], a['donor_build']))
    missing = {os.path.basename(f)[:-5] for f in glob.glob(os.path.join(profiles, '*.json'))} - set(out)
    if missing:
        raise ValueError('no assembly builds the profile %s' % ', '.join(sorted(missing)))
    return out


def unused_entries(ledgers, expected, dev=None):
    """Expected entries that are no set's chain (LEDGERS {set: ledger})."""
    dev = dev_recipes() if dev is None else set(dev)
    used = []
    for led in ledgers.values():
        for path, e in led.items():
            if e['chain']:
                used.append(expected_entry(e, entries_for(path, expected), dev))
    return ['%s: no profile has the chain %s' % (path, ' -> '.join(want['writers']))
            for path, wants in sorted(expected.items()) for want in wants if want not in used]


def render(ledger):
    out = []
    for path, e in sorted(ledger.items()):
        out.append(path)
        out.append('  base     %s · %s%s' % (e['base']['kind'], e['base']['detail'],
                                            ' · declared by ' + e['base']['recipe'] if e['base'].get('recipe') else ''))
        for w in e['writers']:
            if w['action'] == 'origin':
                o = w['origin']
                out.append('  origin   %s  whole file (%s%s)' % (w['recipe'], o['kind'], ', row ' + o['row'] if o.get('row') else ''))
            else:
                out.append('  edits    %s  %s%s' % (w['recipe'], ', '.join(w['edits']), '  + sign' if w['sign'] else ''))
        if e['chain']:
            out.append('  CHAIN    %s' % e['chain'])
        if e['signs'] > 1:
            out.append('  note     signed %d times' % e['signs'])
        for p in e['problems']:
            out.append('  PROBLEM  %s' % p)
    return '\n'.join(out)


def expected_chains(path=EXPECTED):
    """{path: [{"chain", "writers"}]}: the expected chains, the same for every set."""
    data = read_json(path) if os.path.isfile(path) else {}
    return data.get('chains', {})


def write_expected(ledgers, path=EXPECTED, dev=None):
    """Record the chains of LEDGERS ({set: ledger}, every profile's) as the whole list: one entry per different chain,
    without the opt-in writers at a dev set's end when an end-user set has that chain; a pattern already in the list
    stays for the paths it matches. Returns the number of entries."""
    dev = dev_recipes() if dev is None else set(dev)
    patterns = [p for p in expected_chains(path) if '*' in p]
    chains = {}
    for led in sorted(ledgers.values(), key=lambda x: sum(w['recipe'] in dev for e in x.values() for w in e['writers'])):
        for p, e in led.items():
            if not e['chain']:
                continue
            key = next((x for x in patterns if fnmatch.fnmatchcase(p, x)), p)
            wants = chains.setdefault(key, [])
            if not expected_entry(e, wants, dev):
                wants.append({'chain': e['chain'], 'writers': writer_names(e)})
    for wants in chains.values():
        wants.sort(key=lambda w: w['writers'])
    with open(path, 'w') as f:
        f.write(json.dumps({'chains': chains}, indent=1, sort_keys=True) + '\n')
    return sum(len(w) for w in chains.values())


def main(argv):
    args = [a for a in argv if not a.startswith('--')]
    if argv in (['--check'], ['--write-expected']):
        try:
            ledgers = profile_ledgers()
        except (ValueError, OSError, KeyError) as x:
            sys.exit('ledger: %s' % x)
        if argv == ['--write-expected']:
            print('ledger: recorded %d expected chains of %d profiles' % (write_expected(ledgers), len(ledgers)))
            return 0
        expected = expected_chains()
        bad = ['%s: %s' % (n, p) for n, led in sorted(ledgers.items()) for p in lint(led, expected)]
        bad += unused_entries(ledgers, expected)
        print('\n'.join(['PROBLEM: ' + b for b in bad] + ['ledger: %d profiles, %d problems' % (len(ledgers), len(bad))]))
        return 1 if bad else 0
    if len(args) != 3:
        sys.exit(__doc__)
    setfile, target, build_name = args
    setname = os.path.splitext(os.path.basename(setfile))[0]
    try:
        ledger = build(setfile, target, build_name)
    except (ValueError, OSError, KeyError) as x:
        sys.exit('ledger: %s' % x)
    expected = expected_chains()
    problems = lint(ledger, expected)
    if '--json' in argv:
        print(json.dumps({'set': setname, 'files': ledger, 'problems': problems}, indent=1))
    else:
        print(render(ledger))
        print('\nledger: %d declared files, %d chains (%d expected for this set), %d problems' % (
            len(ledger), sum(1 for e in ledger.values() if e['chain']),
            sum(1 for wants in expected.values() for w in wants if applies(w, ledger)), len(problems)))
        for p in problems:
            print('PROBLEM: %s' % p)
    return 1 if problems else 0


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
