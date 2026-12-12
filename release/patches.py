#!/usr/bin/env python3.14
"""patches.py: which patches of a set apply to a build, and at which stage.

  patches.py plan SET TARGET [OS/]BUILD [--locks DIR:DIR...] [--skip-optional GROUP]... [--record FILE] [--packs auto|A,B]
                                     one line per patch that applies, in set order: STAGE NAME [INPUT ...]
                                     (SET = release/sets/SET.txt, TARGET = release/targets/MODEL.json, BUILD the
                                     donor build and OS the macOS 27 build, e.g. 26B131/25G342; it stops when a
                                     recipe that would run does not meet its "requires"). Rows of
                                     optional patches are looked up in --locks (default release/inputs/BUILD then
                                     release/inputs/common); --record writes which optional patches ran or were skipped
                                     --packs: a recipe listed in a pack (packs/NAME.json) runs only when its pack is
                                     selected; auto detects them from the target (OCLP patch sets, board id)
  patches.py packs TARGET            the packs detected for TARGET, with their phase and recipes
  patches.py digests NAME ...        NAME DIGEST12 per patch, for the build record (MANIFEST.txt)
  patches.py tracker [OUT]           the patch tracker (Markdown, made at cut time; stdout by default): every patch,
                                     its digest, sets and proof

  patches.py requires                every recipe's "requires" and "proven_on", or that it has none yet
  patches.py matrix [--json] [--check]
                                     plan only, every profile x target x (os, donor) pair of the assemblies: per cell
                                     the recipes that run, those "requires" refuses (and why), the running ones without
                                     proof there (proven_on), stale proof; --check exits 1 when a "release": true
                                     profile refuses a recipe on its own target and its assemblies' pairs
  patches.py check                   every patch against the patch format below; one line per problem, exit 1 if any
  patches.py release-gate [PROFILE ...]
                                     whether each release profile (default: every one) may ship: release_problems with
                                     the gate, no recipe unproven (no proven_on entry names its digest) or of status
                                     experiment unless release/release-waivers.json holds an owner waiver for that
                                     profile, recipe and digest; with no PROFILE also the USB installer's Recovery
                                     set each release assembly names ("installer"; waivers name "installer": SET);
                                     exit 1 on any problem
  patches.py proofs NAME             every proven_on entry of NAME: current (proves its digest), carried (proves its
                                     installed output) or archived (history; entries are never deleted)
  patches.py outputs --overlays DIR... [--write] [--backfill-from COMMIT]
                                     each recipe's installed-output hash (output_hash) from materialize.py output;
                                     --write records them in release/proof-outputs.json, keyed on the digest
  patches.py digest NAME [--parts]   the recipe's identity: sha256 (format 2) of everything that decides what NAME
                                     installs (recipe_digest); --parts prints what is hashed
  patches.py diff A B                the recipes whose digest differs between A and B (commits, or release.json
                                     files): changed, added, removed; nothing for a range that changes only documents
  patches.py explain [NAME | PATH]   what each declared file comes from and every edit to it, with reasons (one patch,
                                     or every file whose path is or ends with /PATH); no argument: every patch
  patches.py catalog [OUT]           the patch catalog (Markdown, made at cut time; stdout by default): explain for
                                     every patch
  patches.py manifest [...]          what is installable, what each built image has and what is on the test laptops
                                     (docs/MANIFEST.md, and the records it is made from): release/manifest.py

patches/NAME/patch.json: {"stage": "oclp-hook" | "post" | "recovery", "applies": "any" | {"models": [...], "builds":
[...]}, "inputs": [inputs-lock row names], "status": STATUS}. status says what the patch is for: product (meant for the
shipped image), dev (test access and instrumentation), diagnostic (capture for an investigation), experiment,
unfinished, deprecated. The README (how it works, how to verify it, what was tested) is a document: check asks only
that it exists, and nothing in it is part of the recipe's identity.
golden-run takes the oclp-hook and post patches, hao create-installer the recovery ones. A key left out of applies
matches every value. A patch that does not apply is skipped with a note on stderr; a missing or unknown stage or applies
key stops.

Identity is the digest (recipe_digest, format 2): what the recipe installs decides it, nothing else. A README, a test,
a reason or note, a comment in a row file or the folder name changes no digest; a hook, src/, apply.sh, make.sh,
kexts.txt, an edit's bytes, a "files" entry, the declaration keys in DIGEST_FIELDS, a row's sha256 or path, or what
make.sh stages from elsewhere ("make_reads": repository paths, hashed by content) changes it. A recipe whose make.sh
reads a path outside its folder (tools/, release/, src/, a sibling recipe) lists it in "make_reads" (check finds the
ones it can see in make.sh; a make.sh that calls release/build/build lists the target's folder, release/build/build and
release/build/targets.json#NAME for each target it builds: that entry of the table only).

Optional patches ("optional": GROUP in patch.json) need inputs most builders do not have (e.g. caches harvested from a
running laptop). plan skips one, with a note on stderr, when one of its rows is not in the locks or its path is not
there, or when its GROUP is passed to --skip-optional. A row that is there but fails its sha256 stops: a corrupted
input is never skipped. "needs_any": GROUP skips a patch unless a patch of GROUP without needs_any runs (a consumer
with nothing to consume). Rows of patches that are not optional are not looked at here; staging stops on a missing one.

Proof is by digest: "proven_on": [{"model", "os", "donor" (optional), "digest", "evidence"}] records that a boot on
MODEL with OS (and DONOR) proved the recipe whose digest is DIGEST. An entry counts while the recipe's digest is
that one, or while what the recipe installs is unchanged: "output" (optional, computed by patches.py outputs, never
typed) is the installed-output hash at DIGEST, and when release/proof-outputs.json records the same output for the
recipe's current digest the proof carries over (a source move, a deleted hook). Otherwise the entry stays as history
and the recipe is unproven; entries are never deleted (patches.py proofs NAME lists them).
The installed-output hash (output_hash) covers every declared file as materialised (path, sha256, mode, owner,
flags), each file made on the target by its declaration, the content of every input row and, for a recipe with a
"target_step", the content of that step's script and what it stages: the step must be unchanged too.

"files" (optional) declares every file the patch adds or changes on the installed system, for patches.py explain, the
catalog and (later) the ledger: [{"path": RELATIVE, "edits": "edits/FILE.json"} | {"path": RELATIVE, "origin": {"kind":
apple|tahoe|oclp|hao, "row": INPUT_ROW, "name": ..., "note": ...}}], optionally "tree": true (an origin entry
for a folder: every file under it), "install": {"mode", "owner", "flags"} and "source" (where the bytes are inside
the origin row: a relative path, or "ARCHIVE!MEMBER" for a file in a tar; release/materialize.py needs it when the row
is a folder laid out differently from the install path); an edits entry installed under another name than the file it
starts from names that file as "input": {"kind", "path"}. "install" "flags" are chflags names (restricted, schg,
uchg, sunlnk, hidden, nodump): declare what the hook sets, e.g. ["restricted"] where it runs `chflags restricted`.
A file made on the target (an origin without a row, or an external op) may name what it must come after there:
"after": [INSTALLED_PATH | "overlays"] ("overlays": every overlay file installed first). An edits file is an edit spec for
release/host-tools/edit-engine (format in its README) and must name the same path; every patches/NAME/edits/*.json must be declared.
"content": "seed" (the only value; absent means the bytes are the file) marks a file whose installed bytes are a
starting value that macOS legitimately changes after install (a Metal shader cache it appends to on first GPU use); it
needs "reason": a non-empty sentence saying who changes it and why. Both go into the recipe's install manifest
(release/materialize.py, golden-image's manifests), where `hao verify` checks such a file's presence, type, mode, owner
and flags but not its content. "reason" only goes with "content".

"requires" (docs/requires.md) states where a recipe is valid, as data: {"os": ..., "donor": ..., "cpu": ..., "gpu": ...,
"firmware": ...}, every key present, each "any" or a list. os: macOS 27 builds (an assembly's golden_build); donor:
Tahoe donor builds (its donor_build; this replaces "applies"); gpu: GPU families (GPUS), at least one on the Mac;
firmware: the Mac's security chip (FIRMWARE), one of the list; cpu: CPU features, each present, or absent when written
!NAME. plan stops when a recipe that would run does not meet it. "proven_on" (above) records which digest a boot
proved where. Recipes in release/requires-pending.txt have no "requires" yet; the list only shrinks.
"""
import glob, hashlib, json, os, re, sys

def directory(name, root):
    return os.path.join(root, name)


SCHEMA3_DIRS = {'system', 'kernel', 'cryptex', 'metal', 'intel', 'efi', 'recovery'}
SCHEMA3_STATUS_MAP = {'tested': 'product', 'experimental': 'experiment'}


def recipe_file(name, root):
    """Path to NAME's declaration: legacy patches/NAME/patch.json first, then schema 3 patches/*/ID.patch.json."""
    legacy = os.path.join(directory(name, root), 'patch.json')
    if os.path.isfile(legacy):
        return legacy
    candidates = [name]
    if name == 'golden-gate-hd4000-planes':
        candidates.append('hd4000-planes')
    for cid in candidates:
        for cat in sorted(SCHEMA3_DIRS):
            p = os.path.join(root, cat, cid + '.patch.json')
            if os.path.isfile(p):
                return p
    return legacy


def load_recipe(name, root):
    """Load NAME's declaration as a dict; normalizes schema 3 stage 'efi' -> 'post' and status names."""
    p = read_json(recipe_file(name, root))
    if p.get('schema') == 3:
        if p.get('stage') == 'efi':
            p['stage'] = 'post'
        if p.get('status') in SCHEMA3_STATUS_MAP:
            p['status'] = SCHEMA3_STATUS_MAP[p['status']]
    return p


def patch_names(root):
    if not os.path.isdir(root):
        return []
    found = set()
    for n in os.listdir(root):
        if os.path.isdir(os.path.join(root, n)):
            if n == 'packs':
                continue
            if n in SCHEMA3_DIRS and not os.path.isfile(os.path.join(root, n, 'patch.json')):
                for f in os.listdir(os.path.join(root, n)):
                    if f.endswith('.patch.json'):
                        cid = f[:-len('.patch.json')]
                        if cid == 'hd4000-planes':
                            cid = 'golden-gate-hd4000-planes'
                        found.add(cid)
            else:
                found.add(n)
    return sorted(found)

TOP = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
STAGES = ('oclp-hook', 'post', 'recovery')
STATUSES = ('product', 'dev', 'diagnostic', 'experiment', 'unfinished', 'deprecated')
SHIPPING_SETS = ('recovery',)   # sets whose output goes to people: product patches only
APPLIES = ('models', 'builds')
# chflags names a declaration's install "flags" may use; tools/hao/src/livepatch.py FLAG_BITS sets each one
INSTALL_FLAGS = ('restricted', 'schg', 'uchg', 'sunlnk', 'hidden', 'nodump')


def names(setfile):
    """A set's recipe names: a set file (one name per line), or a profile (release/profiles/NAME.json), generated."""
    if str(setfile).endswith('.json'):
        return generate(setfile)
    out = []
    for line in open(setfile):
        line = line.split('#', 1)[0].strip()
        if line:
            out.append(line)
    return out


def applies(rule, model, build):
    if rule == 'any':
        return True
    if not isinstance(rule, dict) or not rule or set(rule) - set(APPLIES):
        raise ValueError('applies must be "any" or an object with %s, not %r' % (' and/or '.join(APPLIES), rule))
    return model in rule.get('models', [model]) and build in rule.get('builds', [build])


REQUIRES = ('os', 'donor', 'cpu', 'gpu', 'firmware')
# GPU families (requires.gpu, a target's facts.gpu): vendor-generation; add one with its first recipe or target
GPUS = ('intel-snb', 'intel-ivb', 'intel-hsw', 'intel-bdw', 'intel-skl', 'intel-kbl', 'nvidia-tesla',
        'nvidia-kepler', 'amd-terascale', 'amd-gcn', 'amd-polaris', 'amd-vega', 'amd-navi')
FIRMWARE = ('none', 't1', 't2')        # the Mac's security chip (requires.firmware, a target's facts.firmware)
BUILD_ID = re.compile(r'\d\d[A-Z]\d{1,4}[a-z]?')
CPU_FEATURE = re.compile(r'!?[a-z0-9][a-z0-9_.]*')
PROVEN_KEYS = {'model', 'os', 'donor', 'digest', 'output', 'evidence'}
SHA256 = re.compile(r'[0-9a-f]{64}')
REQUIRES_PENDING = os.path.join(TOP, 'release', 'requires-pending.txt')


def requires_problems(req):
    """What is wrong with a recipe's "requires" (empty: nothing)."""
    if not isinstance(req, dict):
        return ['requires must be an object with %s' % ', '.join(REQUIRES)]
    bad = []
    if set(req) != set(REQUIRES):
        bad.append('requires needs exactly the keys %s (each "any" or a list)' % ', '.join(REQUIRES))
    ok = dict(os=BUILD_ID.fullmatch, donor=BUILD_ID.fullmatch, cpu=CPU_FEATURE.fullmatch,
              gpu=lambda v: v in GPUS, firmware=lambda v: v in FIRMWARE)
    for k in REQUIRES:
        v = req.get(k)
        if v == 'any' or k not in req:
            continue
        if not (isinstance(v, list) and v and all(isinstance(x, str) for x in v)):
            bad.append('requires.%s must be "any" or a non-empty list' % k)
            continue
        wrong = [x for x in v if not ok[k](x)]
        if wrong:
            known = {'gpu': ' (one of %s)' % ', '.join(GPUS), 'firmware': ' (one of %s)' % ', '.join(FIRMWARE)}
            bad.append('requires.%s: %s not valid%s' % (k, ', '.join(wrong), known.get(k, '')))
    return bad


def proven_problems(proven):
    if not isinstance(proven, list):
        return ['proven_on must be a list of {model, os, donor, digest, evidence}']
    bad = []
    for i, e in enumerate(proven):
        if not isinstance(e, dict) or set(e) - PROVEN_KEYS or not {'model', 'os', 'digest', 'evidence'} <= set(e):
            bad.append('proven_on[%d] needs model, os, digest, evidence (and may have donor), nothing else' % i)
            continue
        if not all(isinstance(e.get(k), str) and BUILD_ID.fullmatch(e[k]) for k in ('os', 'donor') if k in e):
            bad.append('proven_on[%d]: os/donor must be build ids' % i)
        if not (isinstance(e['digest'], str) and SHA256.fullmatch(e['digest'])):
            bad.append('proven_on[%d]: digest must be the recipe digest the boot proved (patches.py digest NAME)' % i)
        if 'output' in e and not (isinstance(e['output'], str) and SHA256.fullmatch(e['output'])):
            bad.append('proven_on[%d]: output must be the installed-output hash of that digest (patches.py outputs)' % i)
        if not (isinstance(e['model'], str) and e['model'] and isinstance(e['evidence'], str) and e['evidence'].strip()):
            bad.append('proven_on[%d]: model and evidence must be named' % i)
    return bad


def target_facts(target):
    """What "requires" is checked against on TARGET (a targets/*.json path or its dict): model, cpu features (OCLP
    hardware profile flags and leafs, lower case; a target without that profile, the generic one, gives its flags as
    "facts" "cpu"), gpu families and firmware (the target's "facts")."""
    t = json.load(open(target)) if isinstance(target, (str, os.PathLike)) else target
    facts = t.get('facts', {})
    cpu = t['oclp_hardware_profile'].get('cpu', {}) if 'oclp_hardware_profile' in t else facts.get('cpu', {})
    return dict(model=t.get('model'), cpu={x.lower() for x in cpu.get('flags', []) + cpu.get('leafs', [])},
                gpu=set(facts.get('gpu', [])), firmware=facts.get('firmware'))


def unmet(req, facts, os_build, donor):
    """Why REQ is not met on FACTS with the two builds (empty: it is). An unknown fact never meets a requirement."""
    why = []
    for key, have in (('os', os_build), ('donor', donor)):
        if req[key] != 'any' and have not in req[key]:
            why.append('%s %s is not one of %s' % (key, have or '(not given: plan OS/BUILD)', ', '.join(req[key])))
    if req['gpu'] != 'any' and not facts['gpu'] & set(req['gpu']):
        why.append('gpu %s is not one of %s' % (', '.join(sorted(facts['gpu'])) or '(unknown)', ', '.join(req['gpu'])))
    if req['firmware'] != 'any' and facts['firmware'] not in req['firmware']:
        why.append('firmware %s is not one of %s' % (facts['firmware'] or '(unknown)', ', '.join(req['firmware'])))
    if req['cpu'] != 'any' and not facts['cpu']:
        why.append('cpu (unknown: the target has no OCLP cpu profile) cannot meet %s' % ', '.join(req['cpu']))
    for f in [] if req['cpu'] == 'any' or not facts['cpu'] else req['cpu']:
        name, absent = f.lstrip('!'), f.startswith('!')
        if (name in facts['cpu']) == absent:
            why.append('cpu %s %s' % (name, 'is present' if absent else 'is missing'))
    return why


def requires_tree_problems(root=os.path.join(TOP, 'patches'), pending=REQUIRES_PENDING, order=None):
    """The tree's rules for "requires": every recipe has it unless pending lists it; pending holds only recipes without
    it; a build id in a recipe's order.txt comment is in its requires.os or requires.donor."""
    bad, have = [], {}
    for name in patch_names(root):
        f = recipe_file(name, root)
        if os.path.isfile(f):
            have[name] = load_recipe(name, root).get('requires')
    waiting = names(pending) if os.path.isfile(pending) else []
    for name, req in have.items():
        if req is None and name not in waiting:
            bad.append('%s: needs "requires" (docs/requires.md)' % name)
        if req is not None and name in waiting:
            bad.append('%s: has "requires": remove it from release/requires-pending.txt' % name)
    bad += ['requires-pending.txt: %s is not a recipe' % n for n in waiting if n not in have]
    order = ORDER if order is None else order
    for line in open(order) if os.path.isfile(order) else []:
        name, _, comment = line.partition('#')
        req = have.get(name.strip())
        if not isinstance(req, dict):
            continue
        scope = set(req.get('os') or []) | set(req.get('donor') or []) if 'any' not in (req.get('os'), req.get('donor')) \
            else None
        for b in sorted(set(BUILD_ID.findall(comment))):
            if scope is not None and b not in scope:
                bad.append('order.txt: %s: the comment names %s, its requires does not' % (name.strip(), b))
    return bad


def requires_table(root=os.path.join(TOP, 'patches')):
    """One line per recipe: name, pack, its "requires" (or PENDING) and how many proven_on entries."""
    out = []
    for name in patch_names(root):
        f = recipe_file(name, root)
        if not os.path.isfile(f):
            continue
        p = load_recipe(name, root)
        req = p.get('requires')
        text = 'PENDING' if req is None else '  '.join('%s=%s' % (k, req.get(k) if req.get(k) == 'any' else
                                                                  ','.join(req.get(k) or [])) for k in REQUIRES)
        out.append('%-36s %-18s %s%s' % (name, p.get('pack', '?'), text,
                                         '  proven_on=%d' % len(p['proven_on']) if p.get('proven_on') else ''))
    return '\n'.join(out)


def proven(p, digest, model=None, os_build=None, donor=None, output=None):
    """The proven_on entries of patch.json P that prove DIGEST (for MODEL and OS_BUILD, and DONOR when the entry names
    one, when those are given), or that prove OUTPUT (the recipe's installed-output hash at DIGEST, from
    release/proof-outputs.json: current_output()), carried over from an earlier digest."""
    return [e for e in p.get('proven_on') or [] if isinstance(e, dict)
            and (e.get('digest') == digest or (output is not None and e.get('output') == output))
            and (model is None or e.get('model') == model) and (os_build is None or e.get('os') == os_build)
            and (donor is None or e.get('donor', donor) == donor)]


def default_locks(build):
    return [os.path.join(TOP, 'release', 'inputs', build), os.path.join(TOP, 'release', 'inputs', 'common')]


def missing_row(row, locks):
    """Why ROW cannot be used (None: it can): no row file in LOCKS, or its path is not there. A row whose file is there
    but is not its sha256 raises: an optional patch is skipped for a missing input, never for a corrupted one."""
    import runpy   # lock.py is not importable under python -I (no script folder on sys.path)
    lock = runpy.run_path(os.path.join(TOP, 'release', 'lock.py'))
    for d in locks:
        if os.path.isfile(os.path.join(d, row)):
            sha, p = lock['rows'](d)[row]
            if not os.path.exists(p):
                return 'row %s: %s is not there' % (row, p)
            # a file row's sha256, or a sealed folder row's content hash (lock.py row_sha256 does both)
            if sha != '-' and lock['row_hash'](d, row, p) != sha:
                raise ValueError('row %s: %s is not %s (a corrupted input stops, it is not skipped)' % (row, p, sha))
            return None
    return 'no row %s in %s' % (row, ', '.join(os.path.relpath(d, TOP) if d.startswith(TOP) else d for d in locks))


PACKS = os.path.join(TOP, 'patches', 'packs')
PHASES = ('installer', 'live-capable')


def load_packs(packs_dir=PACKS, root=os.path.join(TOP, 'patches')):
    """{name: packs/NAME.json}, each with "recipes": the recipes whose patch.json names it ("pack"), in order.txt
    order (a recipe declares its pack; the pack file lists none, docs/layout.md)."""
    out = {}
    for n in sorted(os.listdir(packs_dir)) if os.path.isdir(packs_dir) else []:
        if n.endswith('.json'):
            with open(os.path.join(packs_dir, n)) as f:
                out[n[:-5]] = json.load(f)
    rank = {name: i for i, name in enumerate(order_names(root=root))}
    declared = {}
    for name in patch_names(root) if os.path.isdir(root) else []:
        f = recipe_file(name, root)
        pk = load_recipe(name, root).get('pack') if os.path.isfile(f) else None
        if pk:
            declared.setdefault(pk, []).append(name)
    for pk, names in declared.items():
        if pk in out:
            listed = out[pk].get('recipes', [])
            out[pk]['recipes'] = listed + sorted((x for x in names if x not in listed),
                                                 key=lambda x: (rank.get(x, len(rank)), x))
    return out


ORDER = os.path.join(TOP, 'release', 'order.txt')
PROFILES = os.path.join(TOP, 'release', 'profiles')
TARGETS = os.path.join(TOP, 'release', 'targets')
OCLP_PROFILES = os.path.join(TOP, 'release', 'host-tools', 'oclp-hardware', 'profiles')
ASSEMBLIES = os.path.join(TOP, 'release', 'assemblies')


def set_path(name, top=TOP):
    """The set NAME: its profile (release/profiles/NAME.json, generated) when there is one, else release/sets/NAME.txt
    (the hand sets: legacy runners, the bootstrap and 26A428 sets). NAME may also be the path of a profile file (a
    composed target's, written by hao's compose into its own folder: docs/layout.md, Composed targets)."""
    if name.endswith('.json') and os.sep in name and os.path.isfile(name):
        return name
    profile = os.path.join(str(top), 'release', 'profiles', name + '.json')
    return profile if os.path.isfile(profile) else os.path.join(str(top), 'release', 'sets', name + '.txt')


def target_file(spec, base=None, targets=None):
    """The target file of SPEC (an assembly or a profile, parsed): its "target_file", a composed target's file relative
    to BASE (the folder SPEC was read from), or else TARGETS/TARGET.json (release/targets)."""
    if spec.get('target_file'):
        return os.path.normpath(os.path.join(str(base or TOP), spec['target_file']))
    return os.path.join(targets or TARGETS, spec['target'] + '.json')


def order_names(path=ORDER, root=os.path.join(TOP, 'patches'), group='image'):
    """Every patch in GROUP ('image' or 'recovery') once, in canonical build order derived from
    patches/*/*.patch.json (order_group + order_rank). Explicit file paths are still read for synthetic tests."""
    if group == 'image' and path and os.path.isfile(path):
        return names(path)
    ranked = []
    for n in patch_names(root):
        f = recipe_file(n, root)
        if not f.endswith('.patch.json') or not os.path.isfile(f):
            continue
        with open(f) as fh:
            d = json.load(fh)
        if d.get('order_group') == group and isinstance(d.get('order_rank'), int):
            ranked.append((d['order_rank'], n))
    ranked.sort()
    return [n for _, n in ranked]


def generate(profile, root=os.path.join(TOP, 'patches'), packs=None, order=ORDER, targets=None):
    """A profile's patch list from release/profiles/NAME.json: canonical order filtered to detected/selected packs
    and named recipes, with variants replacing their targets. Profiles with "exact": true select only their listed
    recipes; profiles with "order_group": "recovery" select recovery-stage patches."""
    if isinstance(profile, (str, os.PathLike)):
        with open(profile) as f:
            prof = json.load(f)
        base = os.path.dirname(os.path.abspath(str(profile)))
    else:
        prof, base = profile, None
    group = prof.get('order_group') or 'image'
    variants, named = set(prof.get('variants', [])), set(prof.get('recipes', []))
    ordered = order_names(order, root, group=group)
    if prof.get('exact'):
        return [n for n in ordered if n in named]
    packs = load_packs(root=root) if packs is None else packs
    target = target_file(prof, base, targets)
    if not os.path.isfile(target):
        raise ValueError('profile names unknown target %s (no %s)' % (prof['target'], os.path.relpath(target, TOP)))
    selected = set(prof.get('packs', []))
    if group != 'recovery':
        selected |= set(detect_packs(target, packs))
    unknown = [p for p in prof.get('packs', []) if p not in packs]
    if unknown:
        raise ValueError('profile names unknown packs: %s' % ', '.join(unknown))
    out, replaced = [], set()
    for name in ordered:
        p = load_recipe(name, root)
        if group != 'recovery' and p.get('stage') == 'recovery':
            continue
        if not (p.get('pack') in selected or name in named):
            continue
        if p.get('variant') and p['variant'] not in variants:
            continue
        if p.get('variant') and p.get('replaces'):
            replaced.add(p['replaces'])
        out.append(name)
    return [n for n in out if n not in replaced]


def pack_problems(packs, root=os.path.join(TOP, 'patches')):
    """Problems with packs/*.json: keys, phase, detect rule, and each recipe in at most one pack."""
    bad, member = [], {}
    known = set(patch_names(root))
    for name, p in packs.items():
        where = 'packs/%s.json' % name
        unknown = set(p) - {'format', 'description', 'detect', 'oclp_patchsets', 'phase', 'proven_on', 'recipes',
                            'opt_in', 'layer', 'kind', 'platform'}
        if unknown:
            bad.append('%s: unknown keys %s' % (where, ', '.join(sorted(unknown))))
        if 'opt_in' in p and p['opt_in'] is not True:
            bad.append('%s: opt_in is true or absent' % where)
        if p.get('format') != 1 or p.get('phase') not in PHASES:
            bad.append('%s: needs format 1 and phase %s' % (where, ' or '.join(PHASES)))
        d = p.get('detect')
        if not (isinstance(d, dict) and len(d) == 1 and (
                d.get('any_intel') is True or (isinstance(d.get('oclp_patchsets'), list) and d['oclp_patchsets'])
                or (isinstance(d.get('board_ids'), list) and d['board_ids']))):
            bad.append('%s: detect is one of {"any_intel": true}, {"oclp_patchsets": [...]}, {"board_ids": [...]}' % where)
        for r in p.get('recipes', []):
            if r not in known:
                bad.append('%s: no recipe %s' % (where, r))
            elif r in member:
                bad.append('%s: %s is already in pack %s' % (where, r, member[r]))
            member[r] = name
    return bad


def detect_packs(target, packs=None):
    """Names of the packs TARGET (a targets/*.json path) selects, from its OCLP profile's patch sets and board id."""
    packs = load_packs() if packs is None else packs
    with open(target) as f:
        t = json.load(f)
    return select_packs(oclp_patchsets(target), t.get('board_id'), packs)


def oclp_profile(target):
    """release/host-tools/oclp-hardware/profiles/NAME.json of TARGET (release/targets/NAME.json); for a composed target
    (FOLDER/targets/NAME.json outside release/targets, as hao's compose writes it) FOLDER/oclp/NAME.json beside it."""
    name = os.path.splitext(os.path.basename(str(target)))[0] + '.json'
    folder = os.path.dirname(os.path.abspath(str(target)))
    composed = os.path.join(os.path.dirname(folder), 'oclp', name)
    if os.path.basename(folder) == 'targets' and folder != os.path.abspath(TARGETS) and os.path.isfile(composed):
        return composed
    return os.path.join(OCLP_PROFILES, name)


def oclp_patchsets(target):
    """The OCLP patch sets of TARGET's hardware profile. A target without its profile, or a profile without
    "patchset_order", stops: without it every platform pack goes undetected and the image would get base only."""
    profile = oclp_profile(target)
    if not os.path.isfile(profile):
        raise ValueError('target %s has no OCLP hardware profile (%s): make it with release/host-tools/oclp-hardware before building'
                         % (os.path.basename(str(target)), os.path.relpath(profile, TOP)))
    with open(profile) as f:
        order = json.load(f).get('patchset_order')
    if not isinstance(order, list):
        raise ValueError('%s has no "patchset_order" list' % os.path.relpath(profile, TOP))
    return set(order)


def select_packs(patchsets, board_id, packs=None):
    """Names of the packs a Mac selects from its OCLP patch sets and board id (hao detect uses it on the target)."""
    packs = load_packs() if packs is None else packs
    out = []
    for name, p in packs.items():
        if p.get('opt_in'):
            continue                   # selected only by name (--packs NAME,...), never by detection
        d = p.get('detect', {})
        if d.get('any_intel') or set(patchsets) & set(d.get('oclp_patchsets', [])) or board_id in d.get('board_ids', []):
            out.append(name)
    return out


def plan(setfile, target, build, root=os.path.join(TOP, 'patches'), locks=None, skip=(), record=None, packs=None,
         pack_defs=None):
    """PACKS (names of selected packs, or None for no pack filtering): a recipe listed in a pack that is not selected
    is skipped with a note."""
    """[(stage, name, inputs)] in set order. LOCKS (row folders, searched in order) and SKIP (optional groups to leave
    out) decide which optional patches run; with LOCKS None their rows are not looked at. RECORD, a dict, receives
    {"ran": {name: group}, "skipped": {name: {"group", "reason"}}} for the optional patches that apply."""
    model = json.load(open(target))['model']
    facts = target_facts(target)
    os_build, _, build = str(build).rpartition('/') if '/' in str(build) else (None, '', build)
    out, optional = [], {}
    if record is None:
        record = {}
    record.update(ran={}, skipped={})
    for name in names(setfile):
        p = load_recipe(name, root)
        if p.get('stage') not in STAGES:
            raise ValueError('%s: stage %r is not one of %s' % (name, p.get('stage'), ', '.join(STAGES)))
        try:
            ok = applies('any' if 'requires' in p else p.get('applies'), model, build)
        except ValueError as e:
            raise ValueError('%s: %s' % (name, e))
        if not ok:
            print('patches: %s does not apply to %s %s; skipped' % (name, model, build), file=sys.stderr)
            continue
        if packs is not None:
            defs = pack_defs if pack_defs is not None else load_packs()
            owner = next((pn for pn, pd in defs.items() if name in pd.get('recipes', [])), None)
            # an opt-in pack's recipe runs when the set (its profile) names it; detection never selects those packs
            if owner is not None and owner not in packs and not defs[owner].get('opt_in'):
                print('patches: %s is in pack %s, not selected; skipped' % (name, owner), file=sys.stderr)
                continue
        if 'requires' in p:
            why = unmet(p['requires'], facts, os_build, build)
            if why:
                raise ValueError('%s: requires not met on %s (%s/%s): %s' % (name, model, os_build, build, '; '.join(why)))
        group = p.get('optional')
        if group:
            reason = 'group %s skipped (--skip-optional)' % group if group in skip else None
            for row in p.get('inputs', []) if locks is not None and not reason else []:
                reason = missing_row(row, locks)
                if reason:
                    break
            if reason:
                record['skipped'][name] = dict(group=group, reason=reason)
                print('patches: optional %s skipped: %s' % (name, reason), file=sys.stderr)
                continue
            optional[name] = (group, p.get('needs_any'))
        out.append((p['stage'], name, list(p.get('inputs', []))))
    for name, (group, needs) in optional.items():
        if needs and not any(g == needs and not nn and n not in record['skipped'] for n, (g, nn) in optional.items()):
            reason = 'no provider of optional group %s runs' % needs
            record['skipped'][name] = dict(group=group, reason=reason)
            print('patches: optional %s skipped: %s' % (name, reason), file=sys.stderr)
    out = [o for o in out if o[1] not in record['skipped']]
    record['ran'] = {n: g for n, (g, _) in optional.items() if n not in record['skipped']}
    for g in skip:
        if g not in {g for g, _ in optional.values()} | {v['group'] for v in record['skipped'].values()}:
            print('patches: no patch of optional group %s in %s' % (g, os.path.basename(str(setfile))), file=sys.stderr)
    return out


def read_json(path):
    with open(path) as f:
        return json.load(f)


def build_pairs(assemblies=ASSEMBLIES):
    """{(golden_build, donor_build): [the patch_set of each assembly with both keys]}."""
    pairs = {}
    for n in sorted(os.listdir(assemblies)) if os.path.isdir(assemblies) else []:
        if n.endswith('.json'):
            a = read_json(os.path.join(assemblies, n))
            if a.get('golden_build') and a.get('donor_build'):
                pairs.setdefault((a['golden_build'], a['donor_build']), []).append(a.get('patch_set'))
    return pairs


def proof(p, digest, model, os_build, donor, output=None):
    """("proven", DIGEST) when a proven_on entry for MODEL and OS_BUILD (and DONOR, when the entry names one) proves
    DIGEST, or proves OUTPUT (carried over by installed output, current_output()); ("stale", D) when such entries
    exist but prove other digests and outputs (D: the last one's digest); ("unproven", None)."""
    here = [e for e in p.get('proven_on') or [] if isinstance(e, dict) and e.get('model') == model
            and e.get('os') == os_build and e.get('donor', donor) == donor and isinstance(e.get('digest'), str)]
    if not here:
        return 'unproven', None
    if any(e['digest'] == digest or (output is not None and e.get('output') == output) for e in here):
        return 'proven', digest
    return 'stale', here[-1]['digest']


def matrix(profiles=PROFILES, targets=TARGETS, assemblies=ASSEMBLIES, root=os.path.join(TOP, 'patches'), packs=None,
           order=ORDER):
    """Plan-only cells for every profile x target x (os, donor) build pair of the assemblies: which recipes run, which
    "requires" refuses (with unmet()'s reasons), which running recipes have no proof there (proven_on for the target's
    model and the os build) or only of other digests. Nothing stops the table: every recipe is evaluated."""
    packs = load_packs(root=root) if packs is None else packs
    ids = {}
    pairs = build_pairs(assemblies)
    tnames = sorted(n[:-5] for n in os.listdir(targets) if n.endswith('.json')) if os.path.isdir(targets) else []
    cells = []
    for f in sorted(os.listdir(profiles)) if os.path.isdir(profiles) else []:
        if not f.endswith('.json'):
            continue
        prof, pname = read_json(os.path.join(profiles, f)), f[:-5]
        for tname in tnames:
            tpath = os.path.join(targets, tname + '.json')
            facts = target_facts(tpath)
            try:
                recipes, error = generate(dict(prof, target=tname), root, packs, order, targets), None
            except (ValueError, KeyError, OSError) as e:
                recipes, error = [], str(e)
            for (os_build, donor), sets in sorted(pairs.items()):
                cell = dict(profile=pname, release=prof.get('release') is True, target=tname, model=facts['model'],
                            os=os_build, donor=donor, own=tname == prof.get('target') and pname in sets, error=error,
                            run=[], refused={}, skipped={}, unproven=[], stale={}, host='unrecorded')
                for name in recipes:
                    try:
                        p = load_recipe(name, root)
                        why = unmet(p['requires'], facts, os_build, donor) if 'requires' in p else []
                        if 'requires' not in p and not applies(p.get('applies'), facts['model'], donor):
                            cell['skipped'][name] = 'applies excludes %s %s' % (facts['model'], donor)
                            continue
                    except (ValueError, KeyError, TypeError, OSError) as e:
                        why = [str(e)]
                    if why:
                        cell['refused'][name] = why
                        continue
                    cell['run'].append(name)
                    if name not in ids:
                        ids[name] = recipe_digest(name, root)
                    state, was = proof(p, ids[name], facts['model'], os_build, donor,
                                       current_output(name, ids[name], root))
                    if state != 'proven':
                        cell['unproven'].append(name)
                    if state == 'stale':
                        cell['stale'][name] = 'proven %s, now %s' % (was[:12], ids[name][:12])
                cells.append(cell)
        if prof.get('release') is True and not any(pname in s for s in pairs.values()):
            cells.append(dict(profile=pname, release=True, target=prof.get('target'), own=True, os=None, donor=None,
                              error='no assembly builds this release profile', run=[], refused={}, skipped={},
                              unproven=[], stale={}, host='unrecorded', model=None))
    return cells


def matrix_problems(cells):
    """A release profile must plan cleanly on its own target and its assemblies' build pairs."""
    bad = []
    for c in cells:
        if c['release'] and c['own'] and (c['error'] or c['refused']):
            where = '%s on %s %s/%s' % (c['profile'], c['target'], c['os'], c['donor'])
            bad += ['release %s: %s' % (where, c['error'])] if c['error'] else []
            bad += ['release %s: %s refused: %s' % (where, n, '; '.join(w)) for n, w in c['refused'].items()]
    return bad


def matrix_text(cells):
    out = []
    for c in cells:
        out.append('%-28s %-8s %s/%s  %3d run  %3d refused  %3d unproven  host %s%s%s%s' % (
            c['profile'] + (' (release)' if c['release'] else ''), c['target'], c['os'], c['donor'], len(c['run']),
            len(c['refused']), len(c['unproven']), c['host'], '  [own]' if c['own'] else '',
            '  (%d not applicable)' % len(c['skipped']) if c['skipped'] else '',
            '  ERROR %s' % c['error'] if c['error'] else ''))
        out += ['    refused %s: %s' % (n, '; '.join(w)) for n, w in c['refused'].items()]
        out += ['    stale %s: %s' % (n, w) for n, w in c['stale'].items()]
    return '\n'.join(out)


TRACKED_SETS = ('golden-gate-26B131', 'recovery')


def proof_text(p, digest, name=None, root=os.path.join(TOP, 'patches')):
    """'MODEL OS[/DONOR], ...' of the entries proving DIGEST; 'unproven (N entries for other digests)'; 'unproven'."""
    here = proven(p, digest, output=current_output(name, digest, root)) if name else proven(p, digest)
    if here:
        return ', '.join(sorted({'%s %s%s' % (e['model'], e['os'], '/' + e['donor'] if e.get('donor') else '')
                                 for e in here}))
    other = len(p.get('proven_on') or [])
    return '**unproven**' + (' (%d entr%s for other digests)' % (other, 'y' if other == 1 else 'ies') if other else '')


def tracker(root=os.path.join(TOP, 'patches')):
    """Markdown table of every patch: digest, stage, status, which shipped profiles select it, proof (proven_on entries
    naming its digest). Made at cut time into the release folder; never committed."""
    sets = {s: set(names(set_path(s))) for s in TRACKED_SETS}
    rows = ['# Patch tracker', '',
            'Generated by `python3.14 -I release/patches.py tracker`. Digest: `patches.py digest NAME` (what the',
            'recipe installs). Proof: the proven_on entries that name that digest; a byte change leaves a recipe',
            'unproven, a document change does not.', '',
            'Optional: the patch\'s optional group (skipped when its inputs are missing or the group is skipped).', '',
            '| Patch | Digest | Stage | Status | Optional | ' + ' | '.join(TRACKED_SETS) + ' | Proof |',
            '|---|---|---|---|---|' + '---|' * len(TRACKED_SETS) + '---|']
    for name in patch_names(root):
        pj = recipe_file(name, root)
        if not os.path.isfile(pj):
            continue
        p = load_recipe(name, root)
        digest = recipe_digest(name, root)
        rows.append('| %s | %s | %s | %s | %s | %s | %s |' % (
            name, digest[:12], p.get('stage', '?'), p.get('status', '?'), p.get('optional', ''),
            ' | '.join('x' if name in sets[s] else '' for s in TRACKED_SETS), proof_text(p, digest, name, root)))
    return '\n'.join(rows) + '\n'


# make.sh paths outside the recipe folder: $TOP/PATH, $HERE/../../PATH, ../NAME/PATH (a sibling recipe)
MAKE_TOP = re.compile(r'(?:\$\{?(?:TOP|H%/\*/\*)\}?|\$\{?(?:HERE|H)\}?/\.\./\.\.|(?<![\w.])\.\./\.\.)/'
                      r'([A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+)*)')
# where a make.sh reads the source commit for a VERSION stamp: it names the commit, it is not the recipe's content
SOURCE_STAMP = ('.git', 'release/SOURCE_COMMIT')
MAKE_SIBLING = re.compile(r'(?:\$\{?(?:HERE|H)\}?/|(?<![./\w]))\.\./([a-z0-9][a-z0-9-]*)(?=["/\s]|$)(?:/([A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+)*))?')


def make_reads_problems(d, p, top):
    """"make_reads" is a list of repository paths that exist; every path make.sh names outside the folder is under one."""
    reads = p.get('make_reads', [])
    if not (isinstance(reads, list) and all(isinstance(r, str) and r and not r.startswith('/') and '..' not in r.split('/')
                                            for r in reads)):
        return ['make_reads is a list of repository paths (relative, no ..)']
    bad = ['make_reads: %s is not in the repository' % r for r in reads if read_lines(top, r) == ['missing']]
    reads = [r.split('#', 1)[0] for r in reads]
    f = os.path.join(d, 'make.sh')
    text = open(f, errors='replace').read() if os.path.isfile(f) else ''
    text = '\n'.join(l for l in text.splitlines() if not l.lstrip().startswith('#'))
    named = {m.group(1) for m in MAKE_TOP.finditer(text)}
    named |= {'patches/' + '/'.join(x for x in m.groups() if x) for m in MAKE_SIBLING.finditer(text) if m.group(1) != '..'}
    named |= {'NOTICE.md'} if re.search(r'(?<![\w/])NOTICE\.md', text) else set()
    named |= {w for w in re.findall(r'(?<![\w/$.-])((?:tools|pipeline|release|cache|src)/[A-Za-z0-9_./-]+)', text)}
    for n in sorted(named):
        n = n.rstrip('/')
        if n.startswith('store/') or n in SOURCE_STAMP:
            continue
        # a path cut at a shell variable ($TOP/tools/hao/src/$module.py) is covered by a declared path under it
        if not any(n == r or n.startswith(r + '/') or r.startswith(n + '/') for r in reads):
            bad.append('make.sh reads %s: list it (or a folder above it) in "make_reads"' % n)
    return bad


def check(root=os.path.join(TOP, 'patches'), sets_dir=os.path.join(TOP, 'release', 'sets')):
    """Problems with the patch format, one string each (empty: every patch follows it)."""
    bad = []
    shipping = {s: set(names(os.path.join(sets_dir, s + '.txt'))) for s in SHIPPING_SETS
                if os.path.isfile(os.path.join(sets_dir, s + '.txt'))}
    for name in patch_names(root):
        d = directory(name, root)
        if not os.path.isdir(d):
            continue
        if not os.path.isfile(os.path.join(d, 'patch.json')):
            bad.append('%s: no patch.json' % name)
            continue
        p = json.load(open(os.path.join(d, 'patch.json')))
        if p.get('stage') not in STAGES:
            bad.append('%s: stage %r is not one of %s' % (name, p.get('stage'), ', '.join(STAGES)))
        if p.get('status') not in STATUSES:
            bad.append('%s: status %r is not one of %s' % (name, p.get('status'), ', '.join(STATUSES)))
        for key in ('optional', 'needs_any'):
            if key in p and not (isinstance(p[key], str) and re.fullmatch(r'[a-z0-9][a-z0-9-]*', p[key])):
                bad.append('%s: %s must be a group name (lower-case letters, digits, -)' % (name, key))
        if 'needs_any' in p and 'optional' not in p:
            bad.append('%s: needs_any without optional (a patch that can be skipped must be optional)' % name)
        unknown = set(p) - {'stage', 'applies', 'inputs', 'status', 'optional', 'needs_any', 'files', 'pack', 'variant',
                            'replaces', 'requires', 'proven_on', 'input_reads', 'make_reads', 'target_step',
                            'preconditions'}
        for gone in ('revision', 'validated', 'validated_revision', 'validated_digest'):
            if gone in p:
                bad.append('%s: "%s" is gone: a recipe is its digest, and proof is a proven_on entry naming it' % (name, gone))
                unknown.discard(gone)
        bad += ['%s: %s' % (name, x) for x in make_reads_problems(d, p, os.path.dirname(os.path.abspath(str(root))))]
        if 'input_reads' in p:
            # the only parts of a folder row the recipe reads (release/incremental.py fingerprints those alone)
            bad += ['%s: %s' % (name, x) for x in incremental()['reads_problems'](p)]
        if 'requires' in p:
            bad += ['%s: %s' % (name, x) for x in requires_problems(p['requires'])]
            if 'applies' in p:
                bad.append('%s: "requires" replaces "applies": its builds are requires.donor' % name)
        if 'proven_on' in p:
            bad += ['%s: %s' % (name, x) for x in proven_problems(p['proven_on'])]
        if unknown:
            bad.append('%s: unknown patch.json keys %s' % (name, ', '.join(sorted(unknown))))
        bad += ['%s: %s' % (name, problem) for problem in file_problems(d, p)]
        bad += ['%s: %s' % (name, problem) for problem in target_step_problems(d, p)]
        bad += ['%s: %s' % (name, problem) for problem in precondition_problems(p)]
        if not os.path.isfile(os.path.join(d, 'README.md')):
            bad.append('%s: no README.md' % name)
        for s, members in shipping.items():
            if name in members and p.get('status') != 'product':
                bad.append('%s: status %s, but set %s ships to people (product patches only)' % (name, p.get('status'), s))
    if os.path.abspath(str(root)) == os.path.join(TOP, 'patches'):
        bad += pack_problems(load_packs(), root)
        bad += dev_problems(load_packs(), root, sets_dir)
        bad += layout_problems(root)
        bad += requires_tree_problems(root)
        bad += release_profile_problems(root)
        has_legacy = any(os.path.isfile(os.path.join(directory(n, root), 'patch.json')) for n in patch_names(root))
        if has_legacy:
            bad += waiver_problems(root)
            bad += step_reads_problems(root=root)
    return bad


RELEASE_REFUSED_STATUSES = ('dev', 'diagnostic')   # never shipped: bench and logging-only recipes
RELEASE_GATED_STATUSES = ('experiment',)           # shipped only with an owner waiver, like an unproven recipe
WAIVERS = os.path.join(TOP, 'release', 'release-waivers.json')
WAIVER_REASON = re.compile(r'\bowner (\d{4}-\d{2}-\d{2})\b')


def load_waivers(path=WAIVERS):
    """release/release-waivers.json's waivers (none when the file is not there)."""
    return json.load(open(path)).get('waivers', []) if os.path.isfile(path) else []


def release_problems(name, root=os.path.join(TOP, 'patches'), packs=None, profiles=PROFILES, order=ORDER,
                     gate=True, waivers=None, dev=False):
    """Why the set NAME may not be released (empty: it may): it must be a profile marked "release": true, and none of
    its recipes may come from a dev-layer pack or have a status in RELEASE_REFUSED_STATUSES. With gate (release-cut,
    patches.py release-gate), none may be unproven (no proven_on entry names its digest) or have a status in
    RELEASE_GATED_STATUSES either, unless a waiver (release/release-waivers.json) names this profile, that recipe and
    its digest. With dev (a dev
    candidate, release-cut --candidate --dev; never published) the profile must not be a release profile, and its
    dev-layer and dev/diagnostic recipes are allowed; the gate still applies."""
    f = os.path.join(profiles, name + '.json')
    if not os.path.isfile(f):
        return ['set %s: not a profile (release/profiles/%s.json); only release profiles are released' % (name, name)]
    is_release = json.load(open(f)).get('release') is True
    if dev and is_release:
        return ['profile %s: a release profile is cut without --dev' % name]
    if not dev and not is_release:
        return ['profile %s: not marked "release": true' % name]
    packs = packs if packs is not None else load_packs(root=root)
    waivers = load_waivers() if waivers is None else waivers
    layer = {r: pk.get('layer') for pk in packs.values() for r in pk.get('recipes', [])}
    bad = []
    for r in generate(f, root, packs, order):
        pj = recipe_file(r, root)
        p = load_recipe(r, root) if os.path.isfile(pj) else {}
        status = p.get('status')
        if layer.get(r) == 'dev' and not dev:
            bad.append('profile %s: %s is in a dev-layer pack' % (name, r))
        if status in RELEASE_REFUSED_STATUSES and not dev:
            bad.append('profile %s: %s has status %s' % (name, r, status))
        if not gate:
            continue
        digest = recipe_digest(r, root) if os.path.isfile(pj) else None
        why = (['unproven'] if not proven(p, digest, output=current_output(r, digest, root)) else []) + \
              (['status %s' % status] if status in RELEASE_GATED_STATUSES else [])
        if why and not any(w.get('profile') == name and w.get('recipe') == r and waives(w, digest, root)
                           for w in waivers):
            bad.append('profile %s: %s %s is %s (no owner waiver in release/release-waivers.json)'
                       % (name, r, (digest or '?')[:12], ' and '.join(why)))
    return bad


def waives(w, digest, root=os.path.join(TOP, 'patches')):
    """Whether waiver W covers its recipe at DIGEST: it names that digest, or its "output" (computed by patches.py
    outputs --backfill-from, never typed) is the recipe's recorded installed output at DIGEST (current_output)."""
    return w.get('digest') == digest or bool(w.get('output')) and w.get('output') == current_output(
        str(w.get('recipe')), digest, root)


def installer_sets(assemblies=ASSEMBLIES, profiles=PROFILES):
    """{installer patch set: [assembly names]}: the "installer" {"patch_set", "build"} of every assembly whose profile
    is a release profile (the USB installer's Recovery is part of that release, built by hao create-installer)."""
    out = {}
    for f in sorted(glob.glob(os.path.join(assemblies, '*.json'))):
        a = read_json(f)
        inst = a.get('installer') if isinstance(a, dict) else None
        prof = os.path.join(profiles, '%s.json' % (a.get('patch_set') if isinstance(a, dict) else ''))
        if isinstance(inst, dict) and os.path.isfile(prof) and read_json(prof).get('release') is True:
            out.setdefault(inst.get('patch_set'), []).append(os.path.basename(f)[:-5])
    return out


def installer_problems(name, root=os.path.join(TOP, 'patches'), packs=None, gate=True, waivers=None, dev=False):
    """Why the installer patch set NAME (release/sets/NAME.txt: the USB installer's Recovery recipes) may not ship
    with a release, as release_problems for an image profile: every recipe is a recovery-stage recipe of an
    installer-phase pack, none from a dev-layer pack or of a refused status, and with gate none unproven or of a
    gated status unless a waiver names "installer": NAME, that recipe and its digest (or carries its output)."""
    f = set_path(name)
    if not os.path.isfile(f):
        return ['installer %s: no profile %s' % (name, f)]
    packs = packs if packs is not None else load_packs(root=root)
    waivers = load_waivers() if waivers is None else waivers
    of = {r: pk for pk in packs.values() for r in pk.get('recipes', [])}
    bad = []
    for r in names(f):
        pj = recipe_file(r, root)
        if not os.path.isfile(pj):
            bad.append('installer %s: no recipe %s' % (name, r))
            continue
        p = load_recipe(r, root)
        status, pack = p.get('status'), of.get(r) or {}
        if p.get('stage') != 'recovery' or pack.get('phase') != 'installer':
            bad.append('installer %s: %s is not a recovery recipe of an installer pack' % (name, r))
        if pack.get('layer') == 'dev' and not dev:
            bad.append('installer %s: %s is in a dev-layer pack' % (name, r))
        if status in RELEASE_REFUSED_STATUSES and not dev:
            bad.append('installer %s: %s has status %s' % (name, r, status))
        if not gate:
            continue
        digest = recipe_digest(r, root)
        why = (['unproven'] if not proven(p, digest, output=current_output(r, digest, root)) else []) + \
              (['status %s' % status] if status in RELEASE_GATED_STATUSES else [])
        if why and not any(w.get('installer') == name and w.get('recipe') == r and waives(w, digest, root)
                           for w in waivers):
            bad.append('installer %s: %s %s is %s (no owner waiver in release/release-waivers.json)'
                       % (name, r, digest[:12], ' and '.join(why)))
    return bad


def waiver_problems(root=os.path.join(TOP, 'patches'), packs=None, profiles=PROFILES, order=ORDER, waivers=None):
    """release/release-waivers.json: each waiver names a release profile, a recipe of it and that recipe's current
    digest, or carries its installed output over as proofs do (waives()); other bytes need a new waiver, and a stale
    one must go. It holds the owner's decision with its date."""
    try:
        waivers = load_waivers() if waivers is None else waivers
    except ValueError as e:
        return ['release/release-waivers.json: %s' % e]
    bad, seen = [], set()
    for i, w in enumerate(waivers):
        if not isinstance(w, dict):
            bad.append('waiver %d: not an object' % i)
            continue
        scope = 'installer' if 'installer' in w and 'profile' not in w else 'profile'
        label = 'waiver %d (%s/%s)' % (i, w.get(scope), w.get('recipe'))
        missing = [k for k in (scope, 'recipe', 'digest', 'reason', 'decided') if k not in w]
        if missing:
            bad.append('%s: has no %s' % (label, ', '.join(missing)))
            continue
        if (scope, w[scope], w['recipe']) in seen:
            bad.append('%s: named twice' % label)
        seen.add((scope, w[scope], w['recipe']))
        if not re.fullmatch(r'\d{4}-\d{2}-\d{2}', str(w['decided'])):
            bad.append('%s: decided %r is not YYYY-MM-DD' % (label, w['decided']))
        m = WAIVER_REASON.search(str(w['reason']))
        if not m or m.group(1) != w['decided']:
            bad.append('%s: reason must be the owner\'s decision with its date ("owner %s: ...")' % (label, w['decided']))
        if scope == 'installer':
            # the USB installer's Recovery set of a release assembly (installer_sets): the same rules as a profile's
            setfile = set_path(str(w['installer']))
            pj = recipe_file(str(w['recipe']), root)
            if w['installer'] not in installer_sets(profiles=profiles):
                bad.append('%s: %s is no release assembly\'s installer set' % (label, w['installer']))
            elif not os.path.isfile(pj) or w['recipe'] not in names(setfile):
                bad.append('%s: %s is not in installer set %s' % (label, w['recipe'], w['installer']))
            else:
                digest = recipe_digest(str(w['recipe']), root)
                if not waives(w, digest, root):
                    bad.append('%s: waives %s but the recipe is %s (stale: remove it, or the owner waives %s)'
                               % (label, str(w['digest'])[:12], digest[:12], digest[:12]))
                elif proven(load_recipe(str(w['recipe']), root), digest, output=current_output(str(w['recipe']), digest, root)):
                    bad.append('%s: %s is proven; the waiver is not needed' % (label, digest[:12]))
            continue
        f = os.path.join(profiles, str(w['profile']) + '.json')
        if not os.path.isfile(f) or json.load(open(f)).get('release') is not True:
            bad.append('%s: %s is not a release profile' % (label, w['profile']))
            continue
        pj = recipe_file(str(w['recipe']), root)
        if not os.path.isfile(pj):
            bad.append('%s: no recipe %s' % (label, w['recipe']))
            continue
        if w['recipe'] not in generate(f, root, packs if packs is not None else load_packs(root=root), order):
            bad.append('%s: %s is not in profile %s' % (label, w['recipe'], w['profile']))
            continue
        p = load_recipe(str(w['recipe']), root)
        digest = recipe_digest(str(w['recipe']), root)
        if 'output' in w and not (isinstance(w['output'], str) and SHA256.fullmatch(w['output'])):
            bad.append('%s: output must be the installed-output hash of the waived digest' % label)
        if not pj.endswith('.patch.json'):
            if not waives(w, digest, root):
                bad.append('%s: waives %s but the recipe is %s (stale: remove it, or the owner waives %s)'
                           % (label, str(w['digest'])[:12], digest[:12], digest[:12]))
            elif proven(p, digest, output=current_output(str(w['recipe']), digest, root)) and \
                    p.get('status') not in RELEASE_GATED_STATUSES:
                bad.append('%s: %s is proven and not an experiment; the waiver is not needed' % (label, digest[:12]))
    return bad


def release_profile_problems(root=os.path.join(TOP, 'patches'), packs=None, profiles=PROFILES, order=ORDER,
                             gate=False, names=None, waivers=None):
    """release_problems of every profile marked "release": true (or of NAMES); patches.py check runs it without the
    proof/experiment gate, patches.py release-gate with it."""
    out = []
    every = names is None
    if every:
        names = [os.path.basename(f)[:-5] for f in sorted(glob.glob(os.path.join(profiles, '*.json')))
                 if json.load(open(f)).get('release') is True]
    for n in names:
        out += release_problems(n, root, packs, profiles, order, gate=gate, waivers=waivers)
    if every and profiles == PROFILES:
        # the USB installer's Recovery set each release assembly names is part of that release
        for s in sorted(installer_sets()):
            out += installer_problems(s, root, packs, gate=gate, waivers=waivers)
    return out


LAYERS = ('os', 'platform', 'dev')
KINDS = ('model', 'cpu', 'gpu', 'wifi', 'audio', 'input', 'recovery')


PLATFORM_DATA_KEY = re.compile(r'[a-z][a-z0-9_]*\Z')   # the keys an edit spec's when_target names (release/host-tools/edit-engine)


def target_problems(t):
    """Problems with a target (release/targets/*.json, as a dict): a "model", and "platform_data", when present, an
    object of KEY: any JSON value (data that is the platform's, not the OS layer's; docs/layout.md), each KEY lower
    case. Hooks get it as HAO_TARGET_DATA; an edit spec's "when_target" names one of its keys."""
    bad = []
    if not (isinstance(t.get('model'), str) and t['model']):
        bad.append('needs "model"')
    data = t.get('platform_data', {})
    if not isinstance(data, dict):
        bad.append('platform_data must be an object {KEY: VALUE}')
    else:
        bad += ['platform_data: key %r must be lower-case letters, digits and _' % k
                for k in data if not PLATFORM_DATA_KEY.match(k)]
    return bad


def layout_problems(root=os.path.join(TOP, 'patches'), packs_dir=PACKS, order=ORDER, profiles=PROFILES):
    """docs/layout.md: every recipe declares one pack; a pack declares its layer (a platform pack its kind and
    platform) and lists no recipes; order.txt holds every image recipe once; a variant replaces a recipe of the same
    pack; every profile generates."""
    bad = []
    raw = {}
    for n in sorted(os.listdir(packs_dir)) if os.path.isdir(packs_dir) else []:
        if n.endswith('.json'):
            raw[n[:-5]] = json.load(open(os.path.join(packs_dir, n)))
    for name, d in raw.items():
        if 'recipes' in d:
            bad.append('pack %s: lists recipes; each recipe declares its pack ("pack" in patch.json)' % name)
        if d.get('layer') not in LAYERS:
            bad.append('pack %s: needs "layer": %s' % (name, ' | '.join(LAYERS)))
        if d.get('layer') == 'platform' and (d.get('kind') not in KINDS or not d.get('platform')):
            bad.append('pack %s: a platform pack needs "kind" (%s) and "platform"' % (name, ', '.join(KINDS)))
    for f in sorted(os.listdir(os.path.join(TOP, 'release', 'targets'))):
        if f.endswith('.json'):
            try:
                oclp_patchsets(os.path.join(TOP, 'release', 'targets', f))
                bad += ['%s: %s' % (f, p) for p in target_problems(json.load(open(os.path.join(TOP, 'release', 'targets', f))))]
            except (ValueError, OSError) as x:
                bad.append(str(x))
    ordered = order_names(order, root)
    image = []
    for name in patch_names(root):
        f = recipe_file(name, root)
        if not os.path.isfile(f):
            continue
        p = load_recipe(name, root)
        if p.get('pack') not in raw:
            bad.append('%s: needs "pack" naming a packs/*.json (docs/layout.md)' % name)
        if p.get('stage') != 'recovery' and name != 'opencore-base':
            image.append(name)
        if 'replaces' in p and 'variant' not in p:
            bad.append('%s: "replaces" goes with "variant"' % name)
        if p.get('replaces'):
            other = recipe_file(p['replaces'], root) if p['replaces'] in patch_names(root) else None
            if other is None or not os.path.isfile(other):
                bad.append('%s: replaces unknown recipe %s' % (name, p['replaces']))
            elif load_recipe(p['replaces'], root).get('pack') != p.get('pack'):
                bad.append('%s: replaces %s of another pack' % (name, p['replaces']))
    if ordered:
        bad += ['order.txt: %s is not an image recipe' % n for n in ordered if n not in image]
        bad += ['order.txt: %s is missing' % n for n in image if n not in ordered]
        bad += ['order.txt: %s is listed twice' % n for n in sorted({n for n in ordered if ordered.count(n) > 1})]
    for f in sorted(os.listdir(profiles)) if os.path.isdir(profiles) else []:
        if f.endswith('.json'):
            try:
                generate(os.path.join(profiles, f), root)
            except (ValueError, KeyError, OSError) as x:
                bad.append('profile %s: %s' % (f, x))
    return bad + stock_cache_problems(profiles)


CACHE_VARIANTS = ('cache-fold', 'cache-catalog', 'cache-install')   # the shared-cache rebuild: all of them, or none


def stock_cache_problems(profiles=PROFILES):
    """The shared-cache rebuild is optional, all or nothing (owner, 2026-11-30): a profile with every variant of
    CACHE_VARIANTS may name its "stock_cache" counterpart, the same image with Apple's shared cache (hao build-image
    asks which). That profile has the same target, packs, recipes and release flag, and the same variants less
    CACHE_VARIANTS; at most one profile names it."""
    if not os.path.isdir(profiles):
        return []
    read = {f[:-5]: json.load(open(os.path.join(profiles, f)))
            for f in sorted(os.listdir(profiles)) if f.endswith('.json')}
    bad, named = [], {}
    for name, p in read.items():
        stock = p.get('stock_cache')
        if stock is None:
            continue
        named.setdefault(stock, []).append(name)
        other = read.get(stock)
        if other is None:
            bad.append('profile %s: stock_cache names no profile %s' % (name, stock))
            continue
        if not set(CACHE_VARIANTS) <= set(p.get('variants', [])):
            bad.append('profile %s: stock_cache needs every shared-cache variant (%s)'
                       % (name, ', '.join(CACHE_VARIANTS)))
        for k in ('target', 'packs', 'recipes', 'release'):
            mine, theirs = p.get(k), other.get(k)
            if k in ('packs', 'recipes'):
                mine, theirs = sorted(mine or []), sorted(theirs or [])
            if mine != theirs:
                bad.append('profile %s: its stock_cache %s has another %s' % (name, stock, k))
        if sorted(other.get('variants', [])) != sorted(set(p.get('variants', [])) - set(CACHE_VARIANTS)):
            bad.append('profile %s: its stock_cache %s must have its variants less %s'
                       % (name, stock, ', '.join(CACHE_VARIANTS)))
    bad += ['profile %s is the stock_cache of %s: at most one' % (s, ', '.join(n))
            for s, n in sorted(named.items()) if len(n) > 1]
    return bad


def is_dev_set(name):
    """Sets that may hold status-dev recipes: bench images (dev-*) and the legacy Tahoe bench set (*-dev)."""
    return name.startswith('dev-') or name.endswith('-dev')


def dev_problems(packs, root=os.path.join(TOP, 'patches'), sets_dir=PROFILES):
    """An end-user image carries nothing of a bench image's: every status-dev recipe is in an opt-in pack, only dev
    profiles hold one, and no other recipe switches on a build-wide dev flag (IMAGE_DEV_BUILD is gone)."""
    bad = []
    opt_in = {r for p in packs.values() if p.get('opt_in') for r in p.get('recipes', [])}
    dev = set()
    for name in patch_names(root):
        f = os.path.join(directory(name, root), 'patch.json')
        if os.path.isfile(f) and json.load(open(f)).get('status') == 'dev':
            dev.add(name)
            if name not in opt_in:
                bad.append('%s: status dev, but in no opt-in pack (packs/dev.json)' % name)
    for s in sorted(os.listdir(sets_dir)) if os.path.isdir(sets_dir) else []:
        if s.endswith('.txt') and not is_dev_set(s[:-4]):
            for name in names(os.path.join(sets_dir, s)):
                if name in dev:
                    bad.append('set %s: %s is a dev recipe; only dev-* sets may hold one' % (s[:-4], name))
        elif s.endswith('.json') and not is_dev_set(s[:-5]):
            for name in generate(os.path.join(sets_dir, s), root, packs):
                if name in dev:
                    bad.append('profile %s: %s is a dev recipe; only dev-* profiles may hold one' % (s[:-5], name))
    for name in patch_names(root):
        if name in opt_in:
            continue
        for dirpath, dirs, files in os.walk(directory(name, root)):
            dirs[:] = [x for x in dirs if x not in ('tests', '__pycache__', 'build')]
            for fn in files:
                if fn.endswith(('.sh', '.py')):
                    with open(os.path.join(dirpath, fn), errors='replace') as fh:
                        if 'IMAGE_DEV_BUILD' in fh.read():
                            bad.append('%s: %s reads IMAGE_DEV_BUILD; dev-only content belongs in pack dev'
                                       % (name, os.path.relpath(os.path.join(dirpath, fn), root)))
    return bad

def incremental():
    """release/incremental.py as a module dict."""
    import runpy
    return runpy.run_path(os.path.join(TOP, 'release', 'incremental.py'))


# A recipe is identified by the bytes it installs (docs: patches/README.md "Identity"): recipe_digest, format 2.
DIGEST_FORMAT = 2
# Left out of the recipe folder's files: documents, the declaration (patch.json and edits/ are hashed as their
# operative fields below), tests, and build/ (source whose output is an input row, hashed as that row).
DIGEST_SKIP = {'README.md', 'patch.json', 'edits', 'changes', 'tests', 'build'}
# A folder holding a `make` (a row producer, run by hand into store/artifacts) holds source whose output is an input
# row: that make and the compiled sources and link stubs under it are left out. make.sh (run at build time, its
# output staged and installed) and everything else stay in.
PRODUCER = 'make'
PRODUCER_SOURCE = ('.c', '.h', '.m', '.mm', '.cc', '.cpp', '.swift', '.s', '.S', '.tbd')
# The patch.json keys that change what is installed or where it runs; status, proven_on and input_reads do not.
DIGEST_FIELDS = ('stage', 'applies', 'inputs', 'pack', 'variant', 'replaces', 'requires', 'optional', 'needs_any',
                 'make_reads', 'target_step', 'preconditions')
# Text in edit specs and "files" entries that explains and decides no byte (also any key ending in _note, and an
# origin's display "name").
TEXT_KEYS = frozenset({'reason', 'note', 'evidence', 'asm', 'arg_reasons', 'notes', 'holds_why'})
LICENCE = re.compile(r'(LICEN[CS]E|NOTICE|COPYING)', re.I)


def is_document(name):
    """A Markdown file that is not a licence or notice (documents decide no installed byte)."""
    return name.endswith('.md') and not LICENCE.match(name)


def operative(value, key=None):
    """VALUE without its explanatory text (TEXT_KEYS, *_note, an origin's "name"): what decides bytes."""
    if isinstance(value, dict):
        return {k: operative(v, k) for k, v in sorted(value.items())
                if k not in TEXT_KEYS and not k.endswith('_note') and not (key == 'origin' and k == 'name')}
    if isinstance(value, list):
        return [operative(v) for v in value]
    return value


def row_projection(path):
    """A row file's identity: its 'SHA256 PATH' (or '- PATH') line and its '# check:' lines; other comments go."""
    out = []
    with open(path, errors='replace') as fh:
        for line in fh:
            if line.lstrip().startswith('#'):
                if re.match(r'\s*#\s*check:', line):
                    out.append(' '.join(line.split()))
                continue
            words = line.split('#', 1)[0].split()
            if words:
                out.append(' '.join(words))
    return '\n'.join(out)


def read_lines(top, rel):
    """tree_lines of make_reads entry REL: a path, or `release/build/targets.json#NAME`, one target's entry of the build table
    (canonical JSON), so a recipe built by release/build/build depends on its own targets only, not on every edit of the table."""
    if '#' in rel:
        path, name = rel.split('#', 1)
        if not os.path.isfile(os.path.join(top, path)):
            return ['missing']
        with open(os.path.join(top, path)) as fh:
            entry = json.load(fh)['targets'].get(name)
        if entry is None:
            return ['missing']
        return [' ' + hashlib.sha256(json.dumps(entry, sort_keys=True).encode()).hexdigest()]
    path = os.path.join(top, rel)
    return tree_lines(path, recipe=False) if os.path.exists(path) else ['missing']


def tree_lines(top, recipe=False):
    """['RELPATH SHA256'] for the files under TOP that decide bytes: no caches, documents or tests (and, for a recipe
    folder, nothing of DIGEST_SKIP at its top). Any folder holding a `make` leaves out that make and the
    PRODUCER_SOURCE files under it. A file TOP is one line with an empty name."""
    if os.path.isfile(top):
        with open(top, 'rb') as fh:
            return [' ' + hashlib.sha256(fh.read()).hexdigest()]
    out = []
    producers = []
    for dirpath, dirs, files in os.walk(top):
        rel = os.path.relpath(dirpath, top)
        dirs[:] = sorted(x for x in dirs if x not in ('__pycache__', 'tests')
                         and not (recipe and rel == '.' and x in DIGEST_SKIP))
        if PRODUCER in files:
            producers.append(rel)
        under = any(rel == p or p == '.' or rel.startswith(p + os.sep) for p in producers)
        for f in sorted(files):
            if (recipe and rel == '.' and f in DIGEST_SKIP) or f.endswith('.pyc') or is_document(f) \
                    or f in ('.DS_Store', 'read-from-share.txt'):
                continue   # read-from-share.txt says only where the assembly reads an input from: same bytes
            if under and (f == PRODUCER or f.endswith(PRODUCER_SOURCE)):
                continue
            with open(os.path.join(dirpath, f), 'rb') as fh:
                out.append('%s %s' % (os.path.normpath(os.path.join(rel, f)), hashlib.sha256(fh.read()).hexdigest()))
    return out


def _spec_files(f):
    """Return list of relative edit/change spec paths for a patch.json files entry, or []."""
    if not isinstance(f, dict):
        return []
    if 'edits' in f:
        return [f['edits']] if isinstance(f['edits'], str) else []
    if 'changes' in f:
        c = f['changes']
        if isinstance(c, str):
            return [c]
        if isinstance(c, list) and all(isinstance(x, str) for x in c):
            return list(c)
    return []


def digest_parts(name, root=os.path.join(TOP, 'patches'), inputs=None, top=None):
    """[(kind, text)] that recipe_digest hashes, in order (patches.py digest NAME --parts prints them)."""
    d = directory(name, root)
    top = os.path.dirname(os.path.abspath(root)) if top is None else top
    inputs = os.path.join(top, 'release', 'inputs') if inputs is None else inputs
    rf = recipe_file(name, root)
    if rf.endswith('.patch.json'):
        p = read_json(rf)
        body = {k: v for k, v in p.items() if k not in ('proven_on', 'status', 'summary')}
        parts = [('format', '3'), ('schema3', json.dumps(body, sort_keys=True))]
        rows = set(p.get('inputs', []))
        for dirpath, dirs, files in sorted(os.walk(inputs)):
            dirs.sort()
            for f in sorted(files):
                if f in rows:
                    parts.append(('row', '%s %s' % (os.path.relpath(os.path.join(dirpath, f), inputs),
                                                    row_projection(os.path.join(dirpath, f)).replace('\n', ' | '))))
        return parts
    with open(rf) as fh:
        p = json.load(fh)
    parts = [('format', str(DIGEST_FORMAT))]
    parts += [('file', line) for line in tree_lines(d, recipe=True)]
    parts.append(('declaration', json.dumps({k: p[k] for k in DIGEST_FIELDS if k in p}, sort_keys=True)))
    for f in p.get('files') or []:
        entry = operative(f)
        sfiles = _spec_files(f)
        if sfiles:
            key = 'changes' if 'changes' in f else 'edits'
            loaded = []
            for rel in sfiles:
                spec = os.path.join(d, rel)
                try:
                    with open(spec) as fh:
                        loaded.append(operative(json.load(fh)))
                except (OSError, ValueError):
                    loaded.append('unreadable ' + rel)
            entry[key] = loaded[0] if len(loaded) == 1 else loaded
        parts.append(('declared', json.dumps(entry, sort_keys=True)))
    rows = set(p.get('inputs', [])) | layer_rows(p)
    for dirpath, dirs, files in sorted(os.walk(inputs)):
        dirs.sort()
        for f in sorted(files):
            if f in rows:
                parts.append(('row', '%s %s' % (os.path.relpath(os.path.join(dirpath, f), inputs),
                                                row_projection(os.path.join(dirpath, f)).replace('\n', ' | '))))
    # what make.sh stages from outside the folder, by content only (moving that source keeps the digest)
    staged = []
    for rel in p.get('make_reads') or []:
        path = os.path.join(top, rel)
        if '#' in rel:
            staged.append(hashlib.sha256('\n'.join(read_lines(top, rel)).encode()).hexdigest())
        elif not os.path.exists(path):
            staged.append('missing')
        elif os.path.isfile(path) and os.path.abspath(path).startswith(os.path.abspath(inputs) + os.sep):
            staged.append('row ' + row_projection(path).replace('\n', ' | '))
        else:
            staged.append(hashlib.sha256('\n'.join(tree_lines(path, recipe=False)).encode()).hexdigest())
    parts += [('staged', s) for s in sorted(staged)]
    return parts


def layer_rows(p):
    """The rows that a layer before the recipes installs patch.json P's "layer" files from: no input of the recipe (it
    stages nothing), but the bytes it declares."""
    return {f['origin']['row'] for f in p.get('files') or [] if isinstance(f, dict) and f.get('layer')
            and isinstance(f.get('origin'), dict) and isinstance(f['origin'].get('row'), str)}


def recipe_digest(name, root=os.path.join(TOP, 'patches'), inputs=None, top=None):
    """sha256 (format DIGEST_FORMAT) over what decides what NAME installs: the folder's files without documents,
    tests, build/ and row producers' source (tree_lines); patch.json's DIGEST_FIELDS; each "files" entry and the edit
    spec it names without explanatory text (operative); each input row file's line and check lines (row_projection);
    and the content of what make.sh stages from elsewhere ("make_reads"). Not in it: the folder name, README and
    other documents, status, proven_on, comments."""
    h = hashlib.sha256()
    for kind, text in digest_parts(name, root, inputs, top):
        h.update(b'%s\0%s\n' % (kind.encode(), text.encode()))
    return h.hexdigest()


def digests(root=os.path.join(TOP, 'patches'), top=None):
    """{name: recipe_digest} of every recipe under ROOT."""
    return {n: recipe_digest(n, root, top=top) for n in patch_names(root)
            if os.path.isfile(recipe_file(n, root))}


def tree_digests(ref, top=TOP):
    """{name: digest} of every recipe at REF: a commit of the repository at TOP (its tracked files, hashed by this
    code), or a release.json (its "recipes")."""
    if os.path.isfile(ref):
        rel = read_json(ref)
        recipes = rel.get('recipes') or {}
        old = sorted(n for n, v in recipes.items() if not (isinstance(v, str) and re.fullmatch(r'[0-9a-f]{64}', v)))
        if old:
            raise ValueError('%s: "recipes" holds revisions, not digests (%s ...): cut before digest format 2'
                             % (ref, ', '.join(old[:3])))
        return dict(recipes)
    import subprocess, tarfile, tempfile, io
    try:
        commit = subprocess.run(['git', '-C', str(top), 'rev-parse', '--verify', ref + '^{commit}'], capture_output=True,
                                text=True, check=True).stdout.strip()
    except subprocess.CalledProcessError:
        raise ValueError('%s is neither a release.json nor a commit' % ref)
    raw = subprocess.run(['git', '-C', str(top), 'archive', '--format=tar', commit], capture_output=True,
                         check=True).stdout
    with tempfile.TemporaryDirectory(prefix='patches-diff-') as tmp:
        with tarfile.open(fileobj=io.BytesIO(raw)) as t:
            t.extractall(tmp, filter='data')
        return digests(os.path.join(tmp, 'patches'), top=tmp)


def diff(a, b, top=TOP):
    """Lines naming the recipes whose digest differs between A and B (commits or release.json files): changed,
    added, removed. Empty when every recipe installs the same bytes (a documents-only range)."""
    old, new = tree_digests(a, top), tree_digests(b, top)
    out = []
    for n in sorted(set(old) | set(new)):
        if n not in old:
            out.append('added    %s %s' % (n, new[n][:12]))
        elif n not in new:
            out.append('removed  %s %s' % (n, old[n][:12]))
        elif old[n] != new[n]:
            out.append('changed  %s %s -> %s' % (n, old[n][:12], new[n][:12]))
    return out


# --- target steps: what only the target can do, one declared script per recipe ---

# The script of each stage's target step (golden-image.py runs them; a recovery recipe may not have one).
TARGET_STEP_SCRIPT = {'oclp-hook': 'src/kc-hook.sh', 'post': 'apply.sh', 'recovery': 'apply.sh'}
TARGET_STEP_KEYS = {'script', 'reads', 'writes', 'why'}


def relative_path(x):
    return isinstance(x, str) and x and not x.startswith('/') and '..' not in x.split('/')


def target_step_problems(d, p):
    """patch.json "target_step": {"script", "reads", "writes", "why"}. A recipe whose stage script exists declares
    it (script = TARGET_STEP_SCRIPT[stage]); a recipe without one has no script and installs only its declared
    "files", from the overlays. reads: "row:NAME" (one of its inputs) or an installed path; writes: every installed
    path the step makes, changes or removes (its own declared ones, and others'; "row:NAME!FILE" for every path FILE of
    input NAME lists); why: what only the target can do. Without "whole" the step does
    only that: the build installs the recipe's other declared files from the overlays first. "whole": true marks a
    step that still installs every declared file itself (its files come from the overlays only when all are made on
    the host)."""
    stage = p.get('stage')
    want = TARGET_STEP_SCRIPT.get(stage)
    step = p.get('target_step')
    script = os.path.join(d, want) if want else None
    if step is None:
        if script and os.path.isfile(script):
            return ['%s exists but no "target_step" declares it (a recipe is its overlay files plus at most one '
                    'declared target step)' % want]
        if stage == 'recovery':
            import runpy
            rec = runpy.run_path(os.path.join(TOP, 'release', 'stages', 'rec-files.py'))
            try:
                rec['entries'](p)
            except (ValueError, KeyError, AttributeError) as e:
                return ['recovery files: %s' % e]
        return []
    if stage == 'recovery':
        return ['a recovery recipe has no target step: the installer installs its declared files '
                '(stages/rec-files.py) and its kexts from kexts.txt']
    if not isinstance(step, dict) or set(step) - {'whole'} != TARGET_STEP_KEYS or step.get('whole', True) is not True:
        return ['target_step is {"script", "reads", "writes", "why"} and, for a step that still installs every file '
                'the recipe declares itself, "whole": true']
    bad = []
    if step['script'] != want:
        bad.append('target_step script is %s for stage %s, not %r' % (want, stage, step['script']))
    elif not os.path.isfile(script):
        bad.append('target_step script %s does not exist' % want)
    inputs = set(p.get('inputs') or [])
    for r in step['reads'] if isinstance(step['reads'], list) else [None]:
        if isinstance(r, str) and r.startswith('row:'):
            if r[4:] not in inputs:
                bad.append('target_step reads %s, which is not one of the patch inputs' % r)
        elif not relative_path(r):
            bad.append('target_step reads "row:NAME" or installed paths (relative): %r' % (r,))
    # writes: the recipe's declared paths the step makes, and any other installed path it changes or removes there
    # (another recipe's file, a record of its own run, a cache source it retires)
    # "row:NAME!FILE": every path FILE of that input row lists (its "files"[].path: hao-runtime's embed manifest)
    if not isinstance(step['writes'], list) or not all(relative_path(w) for w in step['writes']) or \
            len(set(step['writes'])) != len(step['writes']):
        bad.append('target_step writes is a list of installed paths (relative), each once')
    for w in step['writes'] if isinstance(step['writes'], list) else []:
        if isinstance(w, str) and w.startswith('row:'):
            row, _, listing = w[4:].partition('!')
            if row not in inputs or not relative_path(listing):
                bad.append('target_step writes %s: "row:NAME!FILE" names one of the patch inputs and the file of it '
                           'that lists the paths' % w)
    if not (isinstance(step['why'], str) and step['why'].strip()):
        bad.append('target_step why: a sentence saying what only the target can do')
    return bad


STEP_READS = os.path.join(TOP, 'release', 'step-reads.json')
STEP_ORDER = {'oclp-hook': 0, 'post': 1}       # layer 7 (recipes) before layer 9 (posts), each in set order
BEFORE_RECIPES_LAYERS = ('golden-system', 'golden-finalize', 'boot-and-esp', 'hardware')
# What may install a "files" entry with "layer": those, golden-image after the last recipe ("posts"), the finish on the
# Mac an image was written to ("finish", tools/hao/src/waydown.py), and hao create-installer for the USB installer's own
# partitions ("create-installer", tools/hao/src/stick.py).
FILE_LAYERS = BEFORE_RECIPES_LAYERS + ('posts', 'finish', 'create-installer')


def step_reads_allow_problems(allow):
    """release/step-reads.json's shape: before_recipes [{path, layer, why[, pack]}], accepts [{recipe, path, why}],
    retires [{recipe, keeps: [path prefixes], why}]."""
    bad = []
    if not isinstance(allow, dict) or allow.get('format') != 1 or \
            set(allow) - {'format', 'note', 'before_recipes', 'accepts', 'retires'}:
        return ['step-reads.json: {"format": 1, "before_recipes", "accepts", "retires"}']
    why = lambda e: isinstance(e.get('why'), str) and e['why'].strip()
    for e in allow.get('before_recipes', []):
        if not (isinstance(e, dict) and set(e) - {'pack'} == {'path', 'layer', 'why'} and relative_path(e['path'])
                and e['layer'] in BEFORE_RECIPES_LAYERS and why(e)):
            bad.append('step-reads.json before_recipes: each is {"path", "layer" (one of %s), "why"[, "pack"]}: %r'
                       % (', '.join(BEFORE_RECIPES_LAYERS), e))
    for e in allow.get('accepts', []):
        if not (isinstance(e, dict) and set(e) == {'recipe', 'path', 'why'} and relative_path(e['path']) and why(e)):
            bad.append('step-reads.json accepts: each is {"recipe", "path", "why"}: %r' % (e,))
    for e in allow.get('retires', []):
        if not (isinstance(e, dict) and set(e) == {'recipe', 'keeps', 'why'} and isinstance(e['keeps'], list)
                and why(e)):
            bad.append('step-reads.json retires: each is {"recipe", "keeps": [path prefixes it makes], "why"}: %r'
                       % (e,))
    return bad


def step_reads_problems(sets=None, root=os.path.join(TOP, 'patches'), allow=STEP_READS):
    """Every installed path a recipe's target_step reads, and every path a precondition wants present, is there at
    that recipe's turn in each generated set (sets: {name: [recipe, ...]}, default one per release/profiles file):
    a declared file or folder of an earlier recipe (or the recipe's own declared files, for its step), a path under a
    declared tree or a parent folder of either, an earlier step's writes, or a path release/step-reads.json lists
    for the layers before the recipes. A step in its "retires" removes what it writes (except its "keeps"): a later
    read of such a path is refused unless "accepts" names the recipe and path (the step takes the folded or absent
    form). A precondition that wants a path absent is refused when an earlier recipe declares it. Every allow entry
    must be used by some set."""
    if isinstance(allow, (str, os.PathLike)):
        allow = read_json(allow) if os.path.isfile(allow) else {'format': 1}
    bad = step_reads_allow_problems(allow)
    if bad:
        return bad
    if sets is None:
        sets = {os.path.basename(f)[:-5]: generate(f, root=root)
                for f in sorted(glob.glob(os.path.join(PROFILES, '*.json')))}
    accepts = {(e['recipe'], e['path']): e for e in allow.get('accepts', [])}
    retires = {e['recipe']: tuple(e['keeps']) for e in allow.get('retires', [])}
    used = set()
    found = {}   # (recipe, what, path, why) -> [set names]
    loaded = {}

    def patch(n):
        if n not in loaded:
            f = os.path.join(directory(n, root), 'patch.json')
            loaded[n] = read_json(f) if os.path.isfile(f) else {}
        return loaded[n]

    for sname, members in sets.items():
        order = sorted((n for n in members if patch(n).get('stage') in STEP_ORDER),
                       key=lambda n: STEP_ORDER[patch(n)['stage']])   # sorted() is stable: set order within a stage
        packs = {patch(n).get('pack') for n in members}
        have = {}       # path -> (provider, is a tree); a tuple provider is a step-reads.json entry
        for e in allow.get('before_recipes', []):
            if 'pack' not in e or e['pack'] in packs:
                have[e['path']] = (('before', e['path']), False)
        for n in order:                # files a layer before the recipes installs, declared by the recipe that owns them
            for f in patch(n).get('files') or []:
                if isinstance(f, dict) and f.get('layer') in BEFORE_RECIPES_LAYERS and relative_path(f.get('path')):
                    have.setdefault(f['path'], (n, bool(f.get('tree'))))
        retired = {}    # path -> the recipe whose step removed it

        def provider(path):
            if path in have:
                return have[path][0]
            for p, (who, tree) in have.items():
                if tree and path.startswith(p + '/'):
                    return who
            for p, (who, _) in have.items():
                if p.startswith(path + '/'):
                    return who
            return None

        def need(n, what, path):
            who = provider(path)
            if who is not None:
                if isinstance(who, tuple):
                    used.add(who)
                return
            if (n, path) in accepts:
                used.add(('accepts', n, path))
                return
            if path in retired:
                why = '%s removes it before (an "accepts" entry in release/step-reads.json if the step takes the ' \
                      'folded form)' % retired[path]
            else:
                why = 'nothing before it in the set provides it (a recipe\'s files or step writes, or ' \
                      'release/step-reads.json before_recipes)'
            found.setdefault((n, what, path, why), []).append(sname)

        for n in order:
            p = patch(n)
            for x in p.get('preconditions') or []:
                if not isinstance(x, dict) or not relative_path(x.get('path')):
                    continue
                if x.get('present') is True:
                    need(n, 'precondition wants present', x['path'])
                elif x.get('present') is False and x['path'] in have and not isinstance(have[x['path']][0], tuple):
                    found.setdefault((n, 'precondition wants absent', x['path'],
                                      '%s declares it before' % have[x['path']][0]), []).append(sname)
            for f in p.get('files') or []:
                if isinstance(f, dict) and relative_path(f.get('path')) and not f.get('layer'):
                    have[f['path']] = (n, bool(f.get('tree')))
                    retired.pop(f['path'], None)
            step = p.get('target_step') if isinstance(p.get('target_step'), dict) else {}
            for r in step.get('reads') or []:
                if relative_path(r) and not r.startswith('row:'):
                    need(n, 'target_step reads', r)
            for w in step.get('writes') or []:
                if not relative_path(w) or w.startswith('row:'):
                    continue
                if n in retires and not w.startswith(retires[n]):
                    have.pop(w, None)
                    retired[w] = n
                else:
                    have[w] = (n, False)
                    retired.pop(w, None)
    bad = ['%s: %s %s, but %s (sets: %s)' % (n, what, path, why, ', '.join(sorted(s)))
           for (n, what, path, why), s in sorted(found.items())]
    for e in allow.get('before_recipes', []):
        if ('before', e['path']) not in used:
            bad.append('step-reads.json before_recipes %s: no read or precondition in any set needs it' % e['path'])
    for (n, path) in accepts:
        if ('accepts', n, path) not in used:
            bad.append('step-reads.json accepts %s %s: in every set something provides it (or %s no longer reads it)'
                       % (n, path, n))
    for n in retires:
        if not any(n in members for members in sets.values()):
            bad.append('step-reads.json retires %s: no set has it' % n)
    return bad


def precondition_problems(p):
    """patch.json "preconditions": [{"path", "present": true|false, "why"}]: installed paths the build checks at the
    recipe's turn, before it installs anything of it (release/stages/golden-overlays.py); a refusal the recipe's
    script made on the target's state, kept without the script."""
    pre = p.get('preconditions')
    if pre is None:
        return []
    if not isinstance(pre, list) or not pre:
        return ['preconditions is a non-empty list of {"path", "present", "why"}']
    bad = []
    for x in pre:
        if not (isinstance(x, dict) and set(x) == {'path', 'present', 'why'} and relative_path(x['path'])
                and isinstance(x['present'], bool) and isinstance(x['why'], str) and x['why'].strip()):
            bad.append('preconditions: each is {"path" (installed, relative), "present": true|false, "why"}: %r' % (x,))
    return bad


# --- proof by installed output: proofs carry over when what a recipe installs is unchanged ---

OUTPUT_FORMAT = 1
OUTPUTS = os.path.join(TOP, 'release', 'proof-outputs.json')
_outputs = {}


def outputs_record(root=os.path.join(TOP, 'patches')):
    """release/proof-outputs.json beside ROOT's patches folder ({} when there is none), read once."""
    path = os.path.join(os.path.dirname(os.path.abspath(root)), 'release', 'proof-outputs.json')
    if path not in _outputs:
        _outputs[path] = read_json(path) if os.path.isfile(path) else {}
    return _outputs[path]


def current_output(name, digest, root=os.path.join(TOP, 'patches')):
    """NAME's installed-output hash when release/proof-outputs.json has one made at DIGEST (its current digest),
    else None: an output hash counts only for the recipe bytes it was computed from."""
    e = (outputs_record(root).get('recipes') or {}).get(name)
    return e['output'] if isinstance(e, dict) and e.get('digest') == digest and e.get('output') else None


def row_content(path):
    """A row file's content identity, without its path: the sha256 (or "-" for a folder row) and the check lines."""
    out = []
    for line in row_projection(path).splitlines():
        words = line.split()
        out.append(line if line.startswith('#') else words[0] if words and SHA256.fullmatch(words[0]) else line)
    return ' | '.join(out)


def step_content(d, p, top):
    """The content of a recipe's target step (its folder's files, as the digest hashes them, and what make.sh stages
    from elsewhere), by sha256 only: moving them changes nothing, a changed byte does."""
    hashes = [line.rsplit(' ', 1)[1] for line in tree_lines(d, recipe=True)]
    for rel in p.get('make_reads') or []:
        hashes += [line.rsplit(' ', 1)[-1] for line in read_lines(top, rel)]
    return hashlib.sha256('\n'.join(sorted(hashes)).encode()).hexdigest()


def _canonical_output_spec(spec):
    """Normalise a Format 2 bytes/doc spec to OUTPUT_FORMAT 1 operative shape (format-only metadata dropped)."""
    if isinstance(spec, dict) and spec.get('format') == 2 and spec.get('kind') in ('bytes', 'doc') and 'edits' in spec:
        out = {k: v for k, v in spec.items() if k not in ('kind', 'holds', 'results')}
        out['format'] = 1
        return out
    return spec


def output_parts(name, report, manifests, root=os.path.join(TOP, 'patches'), locks=None, top=None, step=None):
    """[(kind, text)] that output_hash hashes: every declared file of NAME as the materialiser made it (path, sha256,
    mode, owner, flags, mtime, content; a tar's folders), each declared file made on the target as its operative
    declaration, the sha256 of every input row it installs (LOCKS: row folders in lookup order), and, for a recipe
    with a target step, that step's content (step_content). REPORT and MANIFESTS: a materialize.py --out folder's
    report.json and {pack: manifest.json}. STEP (default: whether patch.json declares "target_step") decides whether
    the step's content is hashed."""
    d = directory(name, root)
    top = os.path.dirname(os.path.abspath(root)) if top is None else top
    p = read_json(os.path.join(d, 'patch.json'))
    files = {m_path: dict(f, pack=pack) for pack, m in manifests.items() for m_path, f in m['files'].items()}
    folders = {k: v for m in manifests.values() for k, v in (m.get('dirs') or {}).items()}
    links = {k: v for m in manifests.values() for k, v in (m.get('links') or {}).items()}
    by_path = {r['path']: r for r in report}
    parts = [('format', str(OUTPUT_FORMAT))]
    for f in sorted((f for f in p.get('files') or [] if isinstance(f, dict)), key=lambda f: f.get('path', '')):
        r = by_path.get(f.get('path'))
        if r and r['outcome'] == 'made':
            for path in r.get('paths', [r['path']]):
                m = files[path]
                parts.append(('file', json.dumps(dict({k: m[k] for k in ('sha256', 'mode', 'owner', 'flags', 'mtime',
                                                                          'content', 'xattrs') if k in m}, path=path),
                                                 sort_keys=True)))
            for folder in r.get('dirs') or []:
                parts.append(('folder', json.dumps(dict(folders.get(folder, {}), path=folder), sort_keys=True)))
            for link in r.get('links') or []:
                parts.append(('link', json.dumps(dict(links.get(link, {}), path=link), sort_keys=True)))
            continue
        entry = operative(f)
        sfiles = _spec_files(f)
        if sfiles:
            loaded = []
            for rel in sfiles:
                try:
                    loaded.append(operative(read_json(os.path.join(d, rel))))
                except (OSError, ValueError):
                    loaded.append('unreadable ' + rel)
            if len(loaded) == 1 and isinstance(loaded[0], dict) and loaded[0].get('format') == 2 \
                    and loaded[0].get('kind') in ('bytes', 'doc') and 'edits' in loaded[0]:
                entry.pop('changes', None)
                entry['edits'] = _canonical_output_spec(loaded[0])
            else:
                key = 'changes' if 'changes' in f else 'edits'
                entry[key] = loaded[0] if len(loaded) == 1 else loaded
        parts.append(('target', json.dumps(dict(entry, outcome=r['outcome'] if r else 'not materialised'),
                                           sort_keys=True)))
    for row in sorted(set(p.get('inputs') or []) | layer_rows(p)):
        lock = next((l for l in locks or [] if os.path.isfile(os.path.join(l, row))), None)
        parts.append(('row', '%s %s' % (row, row_content(os.path.join(lock, row)) if lock else 'missing')))
    if 'target_step' in p if step is None else step:
        parts.append(('step', step_content(d, p, top)))
    return parts


def output_hash(name, report, manifests, root=os.path.join(TOP, 'patches'), locks=None, top=None, step=None):
    """sha256 over output_parts: what NAME installs, independent of where its source lives."""
    h = hashlib.sha256()
    for kind, text in output_parts(name, report, manifests, root, locks, top, step):
        h.update(b'%s\0%s\n' % (kind.encode(), text.encode()))
    return h.hexdigest()


def compute_outputs(folders, golden, donor, root=os.path.join(TOP, 'patches'), top=None, steps=None, also=()):
    """{name: {"digest", "output"}} for every recipe that FOLDERS (materialize.py --out folders) made or deferred a
    file of; a recipe in two folders must hash the same in both. STEPS: {name: whether its step is hashed} from
    another tree (a backfill at an older commit uses today's split), default each patch.json's own. ALSO: recipes of
    the materialised plans that declare no file the folders hold (each is hashed against the first folder)."""
    top = os.path.dirname(os.path.abspath(root)) if top is None else top
    inputs = os.path.join(top, 'release', 'inputs')
    locks = [os.path.join(inputs, 'golden', golden), os.path.join(inputs, donor), os.path.join(inputs, 'common')]
    out = {}
    for folder in folders:
        report = read_json(os.path.join(folder, 'report.json'))
        manifests = {m['pack']: m for m in (read_json(x) for x in sorted(glob.glob(os.path.join(folder, '*',
                                                                                                'manifest.json'))))}
        recipes = {r.get('recipe') for r in report} | {w for r in report for w in r.get('writers') or []}
        recipes |= set(also) - set(out) if folder == folders[0] else set()
        for name in sorted(n for n in recipes if n and os.path.isfile(os.path.join(directory(n, root), 'patch.json'))):
            step = None if steps is None else steps.get(name, True)
            e = dict(digest=recipe_digest(name, root, top=top), output=output_hash(
                name, report, manifests, root, locks, top, step))
            if name in out and {k: out[name][k] for k in ('digest', 'output')} != e:
                raise ValueError('%s: %s and an earlier folder give different outputs' % (name, folder))
            out[name] = dict(e, parts=output_parts(name, report, manifests, root, locks, top, step), locks=locks)
    return out


def backfill(outputs, root=os.path.join(TOP, 'patches'), refresh=False):
    """Add "output" to every proven_on entry that proves a recipe's current digest and has none (OUTPUTS: compute_outputs
    of this tree): an edit of the patch.json text, the entry's other text unchanged. Returns [(name, digest)]."""
    done = []
    for name, e in sorted(outputs.items()):
        path = os.path.join(directory(name, root), 'patch.json')
        text = open(path).read()
        p = json.loads(text)
        for entry in p.get('proven_on') or []:
            if entry.get('digest') == e['digest'] and ('output' not in entry or
                                                       (refresh and entry['output'] != e['output'])):
                old = '"digest": "%s"' % e['digest'] + (', "output": "%s"' % entry['output'] if 'output' in entry else '')
                if text.count(old) != 1:
                    raise ValueError('%s: cannot place the output after %s' % (name, old))
                text = text.replace(old, '"digest": "%s", "output": "%s"' % (e['digest'], e['output']))
                done.append((name, e['digest']))
        if json.loads(text) != p:
            open(path, 'w').write(text)
    return done


def backfill_waivers(outputs, path=WAIVERS, refresh=False):
    """Add "output" to every waiver of release/release-waivers.json that names a recipe's digest in OUTPUTS and has
    none (text edit, as backfill()). Returns [(recipe, digest)]."""
    if not os.path.isfile(path):
        return []
    text = open(path).read()
    data, done = json.loads(text), []
    for w in data.get('waivers', []):
        e = outputs.get(w.get('recipe'))
        if e and w.get('digest') == e['digest'] and ('output' not in w or (refresh and w['output'] != e['output'])):
            done.append((w['recipe'], e['digest']))
    for recipe, digest in sorted(set(done)):
        text = re.sub(r'^( *)"digest": "%s",\n(?: *"output": "[0-9a-f]{64}",\n)?' % digest,
                      lambda m: '%s"digest": "%s",\n%s"output": "%s",\n' % (m.group(1), digest, m.group(1),
                                                                            outputs[recipe]['output']), text, flags=re.M)
    if done:
        new = json.loads(text)
        if [{k: v for k, v in w.items() if k != 'output'} for w in new['waivers']] != \
                [{k: v for k, v in w.items() if k != 'output'} for w in data['waivers']]:
            raise ValueError('release-waivers.json: the output could not be placed')
        open(path, 'w').write(text)
    return done


OWNER_IDS = {'root': 0, 'wheel': 0, 'admin': 80, 'staff': 20, 'daemon': 1}


def image_carry(outputs, image, commit, root=os.path.join(TOP, 'patches'), top=TOP):
    """Computed carry-over from an image built from COMMIT: for a recipe whose proof names its digest at COMMIT,
    whose current output differs from the proof's, but whose every current output part is what that image holds
    (each "file" part's sha256, mode, owner and flags equal the image's file; no part made on the target) and whose
    rows and step are COMMIT's: the proof gets today's output. IMAGE: a folder of overlays.py tree listings
    (System.json, Data.json; *.owners.json for owners). Returns [(name, detail)]."""
    import subprocess, tarfile, tempfile, io
    trees = {}
    for vol in ('System', 'Data'):
        p = os.path.join(image, vol + '.json')
        if os.path.isfile(p):
            e = read_json(p)['entries']
            o = os.path.join(image, vol + '.owners.json')
            owners = read_json(o)['entries'] if os.path.isfile(o) else {}
            trees[vol] = (e, owners)
    raw = subprocess.run(['git', '-C', top, 'archive', '--format=tar', commit], capture_output=True, check=True).stdout
    done = []
    with tempfile.TemporaryDirectory(prefix='patches-image-') as tmp:
        with tarfile.open(fileobj=io.BytesIO(raw)) as t:
            t.extractall(tmp, filter='data')
        then = digests(os.path.join(tmp, 'patches'), top=tmp)
        for name, e in sorted(outputs.items()):
            pj = os.path.join(directory(name, root), 'patch.json')
            p = read_json(pj)
            entries = [x for x in p.get('proven_on') or [] if x.get('digest') == then.get(name)
                       and x.get('output') != e['output']]
            if not entries or not e.get('parts'):
                continue
            ok, why = True, []
            for kind, text in e['parts']:
                if kind == 'file':
                    m = json.loads(text)
                    vol = 'System' if not m['path'].startswith(('Library/', 'private/', 'Users/', 'usr/local/')) else 'Data'
                    tree, owners = trees.get(vol, ({}, {}))
                    h = tree.get(m['path'])
                    u, _, g = m['owner'].partition(':')
                    want = [int(OWNER_IDS.get(u, u)), int(OWNER_IDS.get(g, g))]
                    hown = owners.get(m['path'], h or {})
                    if not h or h.get('sha256') != m['sha256'] or h.get('mode') != m['mode'] or \
                            sorted(h.get('flags', [])) != sorted(m.get('flags', [])) or \
                            [hown.get('uid'), hown.get('gid')] != want:
                        ok = False; why.append(m['path']); break
                elif kind in ('target', 'folder', 'link'):
                    ok = False; why.append('%s part' % kind); break
            if ok:
                base = output_parts(name, [], {}, os.path.join(tmp, 'patches'), e['locks'], tmp,
                                    'target_step' in p)
                now = [x for x in e['parts'] if x[0] in ('row', 'step')]
                if [x for x in base if x[0] in ('row', 'step')] != now:
                    ok = False; why.append('rows or step differ from %s' % commit[:8])
            if ok:
                done += backfill({name: dict(digest=then[name], output=e['output'])}, root, refresh=True)
                done[-1:] = [(name, 'output %s carried from the image of %s' % (e['output'][:12], commit[:8]))]
    return done


def proofs_text(name, root=os.path.join(TOP, 'patches')):
    """patches.py proofs NAME: every proven_on entry, current (proves the digest), carried (proves the current
    installed output, release/proof-outputs.json) or archived (history: neither)."""
    p = read_json(os.path.join(directory(name, root), 'patch.json'))
    digest = recipe_digest(name, root)
    output = current_output(name, digest, root)
    lines = ['%s digest %s, installed output %s' % (name, digest[:12], output[:12] if output else
                                                     'not recorded for this digest (patches.py outputs)')]
    for e in p.get('proven_on') or []:
        state = ('current' if e.get('digest') == digest else
                 'carried' if output and e.get('output') == output else 'archived')
        lines.append('  %-8s %s %s%s digest %s output %s: %s' % (
            state, e.get('model'), e.get('os'), '/' + e['donor'] if e.get('donor') else '', e.get('digest', '?')[:12],
            e.get('output', '-')[:12], e.get('evidence')))
    if not p.get('proven_on'):
        lines.append('  no proofs')
    return '\n'.join(lines)


def edit_spec():
    """Inline spec helpers (replaces retired release/host-tools/edit-engine/src/spec.py)."""
    ORIGINS = ('apple', 'tahoe', 'oclp', 'hao', 'opencore')
    EXTERNAL_INPUTS = {'oc.bind-kernel-repairs': ('kernel_collection',), 'hao.stamp': ('kernel_collection',)}
    def hexbytes(s):
        return bytes.fromhex(re.sub(r'\s+', '', s))
    def spaced(b):
        return ' '.join('%02x' % x for x in b)
    def origin_text(o):
        if not isinstance(o, dict):
            return str(o or '')
        prefix = 'every file under it from ' if o.get('tree') else ''
        kind = o.get('kind', '')
        extra = []
        if o.get('row'):
            extra.append('row ' + str(o['row']))
        for k in ('name', 'build', 'source', 'file'):
            if o.get(k):
                extra.append(str(o[k]))
        tail = ' (%s)' % ', '.join(extra) if extra else ''
        return prefix + kind + tail
    def sign_text(s):
        if isinstance(s, dict):
            return s.get('mode') or ('ad-hoc' if s.get('adhoc') else json.dumps(s, sort_keys=True))
        return str(s)
    def edit_summary(e):
        kind = e.get('kind') or e.get('op') or 'edit'
        off = e.get('at', e.get('offset'))
        at = ' at %#x' % off if isinstance(off, int) else ''
        return '%s%s' % (kind, at)
    def load(path):
        return read_json(path)
    def validate(spec):
        bad = []
        if not isinstance(spec, dict):
            return ['spec must be an object']
        if not spec.get('path'):
            bad.append('missing path')
        if not isinstance(spec.get('edits'), list):
            bad.append('missing edits list')
        else:
            for e in spec['edits']:
                if not isinstance(e, dict):
                    bad.append('edit must be an object')
                elif not isinstance(e.get('reason'), str) or not e['reason'].strip():
                    bad.append('%s: reason is required' % e.get('id', '?'))
        return bad
    def describe(spec):
        out = [spec.get('path', '?'), '  origin   %s' % origin_text(spec.get('origin'))]
        for i, e in enumerate(spec.get('edits') or [], 1):
            out.append('  %d. %s  %s' % (i, e.get('id', '?'), edit_summary(e)))
        return out
    return dict(ORIGINS=ORIGINS, EXTERNAL_INPUTS=EXTERNAL_INPUTS, hexbytes=hexbytes, spaced=spaced,
                origin_text=origin_text, sign_text=sign_text, edit_summary=edit_summary,
                load=load, validate=validate, describe=describe)


SEED = 'seed'


def seed_problems(f):
    """Problems with a "files" entry F's "content" and "reason": content is "seed" or absent, a seed needs a non-empty
    reason, and a reason goes only with content."""
    if 'content' not in f:
        return ['files: %s: "reason" goes with "content": "seed"' % f.get('path')] if 'reason' in f else []
    if f['content'] != SEED:
        return ['files: %s: content is "seed" (bytes macOS changes after install) or absent, not %r'
                % (f.get('path'), f['content'])]
    r = f.get('reason')
    if not isinstance(r, str) or not r.strip():
        return ['files: %s: "content": "seed" needs a "reason" (who changes the file after install, and why)'
                % f.get('path')]
    return []


def row_known(name, inputs=os.path.join(TOP, 'release', 'inputs')):
    return any(name in files for _, _, files in os.walk(inputs))


def file_problems(d, p):
    """Problems with patch.json "files" in patch folder D, and edits/*.json files it does not declare."""
    files = p.get('files')
    declared, bad = set(), []
    if files is not None:
        S = edit_spec()
        if not isinstance(files, list) or not files:
            return ['files must be a non-empty list']
        paths = set()
        for f in files:
            has_spec = ('edits' in f) or ('changes' in f)
            if not isinstance(f, dict) or set(f) - {'path', 'edits', 'changes', 'origin', 'tree', 'install', 'source', 'input',
                                                    'after', 'content', 'reason', 'unpack', 'exclude', 'layer'} \
                    or (('edits' in f) and ('changes' in f)) \
                    or has_spec == ('origin' in f):
                bad.append('files: each entry is {"path", "changes"|"edits"} or {"path", "origin"} (+ "tree", "install"): %s'
                           % json.dumps(f))
                continue
            after = f.get('after')
            if after is not None and (not isinstance(after, list) or not after or not all(
                    isinstance(a, str) and (a == 'overlays' or (a and not a.startswith('/') and '..' not in a.split('/')))
                    for a in after)):
                bad.append('files: %s: after is a list of installed paths (relative) or "overlays" (every overlay file '
                           'installed first), what a file made on the target must come after' % f.get('path'))
            bad += seed_problems(f)
            layer = f.get('layer')
            if layer is not None:
                o = f.get('origin') if isinstance(f.get('origin'), dict) else {}
                if layer not in FILE_LAYERS or set(f) - {'path', 'origin', 'tree', 'install', 'layer'} or \
                        set(o) - {'kind', 'name', 'row', 'note'} or not str(o.get('note', '')).strip():
                    bad.append('files: %s: "layer" (%s) says what installs it instead of the recipe; it goes with '
                               '{"path", "origin": {"kind", "row", "name", "note" (what it is for)}, "tree", "install"}'
                               % (f.get('path'), ', '.join(FILE_LAYERS)))
                elif 'row' in o and not row_known(o['row']):
                    bad.append('files: %s: origin row %s is no file under release/inputs' % (f.get('path'), o['row']))
            src = f.get('source')
            if src is not None and (not isinstance(src, str) or 'origin' not in f or not f['origin'].get('row')
                                    or src.startswith('/') or '..' in src.replace('!', '/').split('/')):
                bad.append('files: %s: source is a relative path inside the origin row ("ARCHIVE!MEMBER" for a '
                           'file in a tar), and needs an origin with a row' % f.get('path'))
            inp = f.get('input')
            if inp is not None and (not has_spec or not isinstance(inp, dict) or inp.get('kind') not in S['ORIGINS']
                                    or set(inp) not in ({'kind', 'path'}, {'kind', 'row'})
                                    or str(inp.get('path', '')).startswith('/')
                                    or ('row' in inp and inp['row'] not in p.get('inputs', []))):
                bad.append('files: %s: input is {"kind": %s, "path": RELATIVE} (the installed file an edits/changes entry starts '
                           'from) or {"kind", "row": INPUT_ROW} (bytes from one of the patch inputs)'
                           % (f.get('path'), '|'.join(S['ORIGINS'])))
            if 'tree' in f and (f['tree'] is not True or has_spec):
                bad.append('files: %s: "tree": true goes with an origin (every file under the folder)' % f.get('path'))
            unpack = f.get('unpack')
            if unpack is not None and (unpack is not True or '!' not in str(src or '') or 'mode' in (f.get('install') or {})):
                bad.append('files: %s: "unpack": true installs what an archive of the row unpacks at its "source" '
                           '("ARCHIVE!MEMBER", ARCHIVE empty for the row file itself), with each member\'s own mode, '
                           'owner, flags and extended attributes; install may give "owner", "flags" (added), '
                           '"mode_clear" and "drop_xattrs", never "mode"' % f.get('path'))
            exclude = f.get('exclude')
            if exclude is not None and (not unpack or not f.get('tree') or not isinstance(exclude, list) or not exclude
                                        or not all(relative_path(x) for x in exclude)):
                bad.append('files: %s: exclude is a list of paths under an unpacked tree, left out with everything '
                           'below them' % f.get('path'))
            inst = f.get('install')
            extra = {'mode_clear', 'drop_xattrs'} if unpack else {'mode_clear'} if (f.get('origin') or {}).get('build') \
                else set()
            if inst is not None and isinstance(inst, dict) and unpack and (
                    ('mode_clear' in inst and not re.fullmatch(r'0[0-7]{3}', str(inst['mode_clear'])))
                    or not isinstance(inst.get('drop_xattrs', []), list)):
                bad.append('files: %s: install mode_clear is "0022" (the bits chmod -R removes), drop_xattrs a list '
                           'of names' % f.get('path'))
            if inst is not None and (not isinstance(inst, dict) or set(inst) - {'mode', 'owner', 'flags', 'keep'} - extra
                                     or ('keep' in inst and (inst['keep'] is not True or set(inst) != {'keep'}))
                                     or ('mode' in inst and not re.fullmatch(r'0[0-7]{3,4}', str(inst['mode'])))
                                     or ('owner' in inst and not re.fullmatch(r'[a-z_0-9]+:[a-z_0-9]+', str(inst['owner'])))
                                     or not isinstance(inst.get('flags', []), list)
                                     or set(inst.get('flags', [])) - set(INSTALL_FLAGS)):
                bad.append('files: %s: install is {"mode": "0644", "owner": "root:wheel", "flags": [%s]}'
                           % (f.get('path'), ', '.join(INSTALL_FLAGS)))
            path = f.get('path')
            if not (isinstance(path, str) and path and not path.startswith('/') and '..' not in path.split('/')):
                bad.append('files: path must be relative to the installed system: %r' % (path,))
                continue
            if path in paths:
                bad.append('files: %s declared twice' % path)
            paths.add(path)
            if 'origin' in f:
                o = f['origin']
                if not isinstance(o, dict) or o.get('kind') not in S['ORIGINS'] or set(o) - {
                        'kind', 'name', 'row', 'note', 'file', 'build', 'system', 'moved_from', 'folder'}:
                    bad.append('files: %s: origin is {"kind": %s, "row" | "file" | "build" | "system" | "moved_from", '
                               '"name", "note"}' % (path, '|'.join(S['ORIGINS'])))
                elif ({'system', 'moved_from'} & set(o)) and p.get('stage') != 'recovery':
                    bad.append('files: %s: "system" and "moved_from" are recovery origins (stages/rec-files.py)'
                               % path)
                elif 'folder' in o and (o['folder'] is not True or o.get('kind') != 'hao' or len(set(o) - {'kind', 'folder', 'name', 'note'})
                                        or not (f.get('install') or {}).get('mode') or set(f) - {'path', 'origin', 'install'}):
                    bad.append('files: %s: a folder is {"path", "origin": {"kind": "hao", "folder": true}, "install": '
                               '{"mode", "owner"}}' % path)
                elif len({'row', 'file', 'build', 'system', 'moved_from', 'folder'} & set(o)) > 1:
                    bad.append('files: %s: an origin names one source' % path)
                elif 'build' in o and not (isinstance(o['build'], str) and '/' not in o['build']
                                           and os.path.isfile(os.path.join(d, 'make.sh'))):
                    bad.append('files: %s: origin build names a make.sh output (a file name in build/)' % path)
                elif 'system' in o and o['system'] is not True:
                    bad.append('files: %s: origin system is true (the root-patched System\'s file or folder)' % path)
                elif 'moved_from' in o and not relative_path(o['moved_from']):
                    bad.append('files: %s: origin moved_from is a path of the same volume' % path)
                elif 'row' in o and o['row'] not in p.get('inputs', []) and not layer:
                    bad.append('files: %s: origin row %s is not one of the patch inputs' % (path, o['row']))
                elif 'file' in o and (o.get('kind') != 'hao' or 'row' in o or not relative_path(o['file'])
                                      or not os.path.isfile(os.path.join(d, o['file']))):
                    bad.append('files: %s: origin file is a file of the recipe folder (kind hao, no row): %r'
                               % (path, o.get('file')))
                continue
            if 'edits' in f:
                rels = [f['edits']] if isinstance(f['edits'], str) else []
                prefix = 'edits/'
            else:
                raw_c = f['changes']
                rels = [raw_c] if isinstance(raw_c, str) else (list(raw_c) if isinstance(raw_c, list) else [])
                prefix = 'changes/'
            if not rels or not all(isinstance(r, str) and r.startswith(prefix) and r.endswith('.json') and '..' not in r for r in rels):
                bad.append('files: %s: %s must be "%sNAME.json"' % (path, prefix.rstrip('/'), prefix))
                continue
            for rel in rels:
                declared.add(rel)
                try:
                    spec = S['load'](os.path.join(d, rel))
                except (OSError, ValueError) as e:
                    bad.append('%s: %s' % (rel, e))
                    continue
                bad += ['%s: %s' % (rel, problem) for problem in S['validate'](spec)]
                if spec.get('path') != path:
                    bad.append('%s: names %s, patch.json files says %s' % (rel, spec.get('path'), path))
    for sub in ('edits', 'changes'):
        folder = os.path.join(d, sub)
        for n in sorted(os.listdir(folder)) if os.path.isdir(folder) else []:
            if n.endswith('.json') and sub + '/' + n not in declared:
                bad.append('%s/%s is not declared in patch.json files' % (sub, n))
    return bad


def _merged_spec(d, f, S):
    rels = _spec_files(f)
    if not rels:
        return None
    specs = [S['load'](os.path.join(d, rel)) for rel in rels]
    if len(specs) == 1:
        return specs[0]
    merged = dict(specs[0])
    edits = []
    for sp in specs:
        edits.extend(sp.get('edits') or [])
        if sp.get('sign'):
            merged['sign'] = sp['sign']
    merged['edits'] = edits
    return merged


def declared_files(root=os.path.join(TOP, 'patches')):
    """[(patch, digest, status, path, origin or None, spec or None, entry)] for every declared file, in patch order
    (entry: the patch.json "files" entry itself, for its "install" and "after")."""
    S = edit_spec()
    out = []
    for name in patch_names(root):
        pj = recipe_file(name, root)
        if not os.path.isfile(pj):
            continue
        p = load_recipe(name, root)
        if p.get('schema') == 3:
            has_any = bool(p.get('install') or p.get('edit') or p.get('late'))
            digest = recipe_digest(name, root) if has_any else None
            for ins in p.get('install') or []:
                origin = dict(ins.get('origin') or {}, tree=bool(ins.get('tree')))
                inst = {k: ins[k] for k in ('mode', 'owner', 'flags') if k in ins}
                entry = {'path': ins['to'], 'origin': origin, 'install': inst}
                if ins.get('seed'):
                    entry['content'] = SEED
                    entry['reason'] = ins.get('seed_reason', '')
                out.append((name, digest, p.get('status'), ins['to'], origin, None, entry))
            for ed in p.get('edit') or []:
                spec = {'path': ed['path'], 'origin': ed.get('origin') or {}, 'edits': ed.get('ops') or [],
                        'sign': ed.get('sign')}
                inst = {k: ed[k] for k in ('mode', 'owner', 'flags') if k in ed}
                entry = {'path': ed['path'], 'install': inst}
                out.append((name, digest, p.get('status'), ed['path'], None, spec, entry))
            continue
        digest = recipe_digest(name, root) if p.get('files') else None
        for f in p.get('files', []):
            spec = _merged_spec(directory(name, root), f, S)
            origin = dict(f['origin'], tree=True) if f.get('tree') else f.get('origin')
            out.append((name, digest, p.get('status'), f['path'], origin, spec, f))
    return out


# What the materialiser writes for a file whose declaration has no "install" (release/materialize.py).
DEFAULT_INSTALL = 'root:wheel, 0755 for a Mach-O, 0644 otherwise, no flags (a tar member keeps its own mode and owner)'


def install_text(install):
    """'mode 0644, owner root:wheel, flags restricted' for a declaration's "install" (None: nothing declared)."""
    if not install:
        return None
    parts = ['mode %s' % install['mode']] if install.get('mode') else []
    parts += ['owner %s' % install['owner']] if install.get('owner') else []
    parts += ['flags %s' % ', '.join(install['flags'])] if install.get('flags') else []
    return ', '.join(parts) or 'no attributes'


def after_list(entry, spec, S):
    """[(installed path or "overlays", why or None)]: what the file is made after on the target, the installed files its
    spec's external ops read, then the entry's "after", as release/materialize.py orders deferred files."""
    out = []
    for e in (spec or {}).get('edits', []):
        if e.get('kind') == 'op':
            for arg in S['EXTERNAL_INPUTS'].get(e['op'], ()):
                if e.get('args', {}).get(arg):
                    out.append((e['args'][arg], '%s reads it' % e['op']))
    return out + [(a, None) for a in entry.get('after') or []]


def after_text(item, code=False):
    path, why = item
    if path == 'overlays':
        return 'every overlay file installed first'
    return ('`%s`' % path if code else path) + (' (%s)' % why if why else '')


def explain(what=None, root=os.path.join(TOP, 'patches')):
    """Plain text: every declared file of patch WHAT, or every file whose path is or ends with /WHAT (all: None)."""
    S = edit_spec()
    rows = [r for r in declared_files(root)
            if what is None or r[0] == what or r[3] == what or r[3].endswith('/' + what.lstrip('/'))]
    if not rows:
        raise ValueError('no declared file or patch matches %r (patches declare files in patch.json "files")' % what)
    out = []
    for name, digest, _, path, origin, spec, entry in rows:
        if out:
            out.append('')
        if spec:
            out += S['describe'](spec)
        else:
            out += [path, '  origin   %s' % S['origin_text'](origin)]
            if origin.get('note'):
                out.append('  note     %s' % origin['note'])
        if entry.get('layer'):
            out.append('  install  by the %s layer%s%s' % (
                entry['layer'], ', before any recipe' if entry['layer'] in BEFORE_RECIPES_LAYERS else '',': ' + install_text(entry['install']) if install_text(entry.get('install')) else ''))
            out.append('  recipe   %s %s' % (name, digest[:12]))
            continue
        out.append('  install  %s' % (install_text(entry.get('install')) or 'default: ' + DEFAULT_INSTALL))
        if entry.get('content') == SEED:
            out.append('  content  seed: %s' % entry.get('reason'))
        after = after_list(entry, spec, S)
        if after:
            out.append('  after    %s' % '; '.join(after_text(i) for i in after))
        out.append('  recipe   %s %s' % (name, digest[:12]))
    return '\n'.join(out)


def sentence(text):
    text = text.strip()
    return text[:1].upper() + text[1:] + ('' if text.endswith('.') else '.')


def attributes(entry, spec, S):
    """' Installed mode 0644, owner root:wheel. Made after `X`.' for a catalog line ('' when the entry has neither)."""
    out = ''
    if entry.get('content') == SEED:
        out += ' Seed (macOS changes it after install): %s' % sentence(entry.get('reason', ''))
    if install_text(entry.get('install')):
        out += ' Installed %s.' % install_text(entry['install'])
    after = after_list(entry, spec, S)
    if after:
        out += ' Made after %s.' % ', '.join(after_text(i, code=True) for i in after)
    return out


def catalog(root=os.path.join(TOP, 'patches')):
    """The patch catalog: every declared file, its origin and each edit with its reason. Made at cut time into the
    release folder (patches.py catalog OUT); never committed."""
    S = edit_spec()
    rows = declared_files(root)
    declaring = sorted({r[0] for r in rows})
    others = [n for n in patch_names(root) if n not in declaring and os.path.isfile(recipe_file(n, root))]
    md = ['# Patch catalog', '',
          'Generated by `python3.14 -I release/patches.py catalog` from each patch.json `files` and its `changes/*.json`',
          '(Format 2 patch specs for work/patch and cmd/hao-patch).',
          '`python3.14 -I release/patches.py explain NAME|PATH` prints the same for one patch or file.',
          'A file is installed with the attributes its declaration gives (*installed*: mode, owner, chflags); one',
          'without them gets %s.' % DEFAULT_INSTALL,
          'A file made on the target lists what it is made *after* there. A *seed* file is a starting value macOS',
          'changes after install (`"content": "seed"` with a `"reason"`): `hao verify` checks it is there with its',
          'attributes, not its bytes.',
          'A patch without a *target step* is installed from the overlays only; one with a target step runs that',
          'script when anything it declares can only be made on the target (its line says why).', '',
          '%d of %d patches declare their files so far.' % (len(declaring), len(declaring) + len(others)), '']
    for name in declaring:
        mine = [r for r in rows if r[0] == name]
        md += ['## %s' % name, '', 'Digest %s, status %s. Recipe: `patches/%s`.' % (mine[0][1][:12], mine[0][2], name), '']
        step = load_recipe(name, root).get('target_step')
        if isinstance(step, dict):
            md += ['Target step `%s`: %s' % (step.get('script'), step.get('why')), '']
        else:
            md += ['No target step: every file below comes from the overlays.', '']
        groups = {}
        key = lambda origin, entry: json.dumps([origin, entry.get('install'), entry.get('after'), entry.get('content'),
                                                entry.get('reason')], sort_keys=True)
        for _, _, _, path, origin, spec, entry in mine:
            if not spec:
                groups.setdefault(key(origin, entry), []).append(path)
        large = {k: v for k, v in groups.items() if len(v) > 10}
        for k, paths in large.items():
            origin, install, after, content, reason = json.loads(k)
            prefix = os.path.commonpath(paths) if len(paths) > 1 else os.path.dirname(paths[0])
            where = 'under `%s/`' % prefix if prefix else 'in several folders'
            md.append('- %d whole files from %s, %s (for example `%s`).%s%s Listed by `patches.py explain %s`.' % (
                len(paths), S['origin_text'](origin), where, os.path.relpath(paths[0], prefix) if prefix else paths[0],
                ' ' + sentence(origin['note']) if origin.get('note') else '',
                attributes({'install': install, 'after': after, 'content': content, 'reason': reason}, None, S), name))
        for _, _, _, path, origin, spec, entry in mine:
            if not spec and key(origin, entry) in large:
                continue
            if not spec:
                md.append('- `%s`: whole file from %s.%s%s' % (path, S['origin_text'](origin),
                                                                ' ' + sentence(origin['note']) if origin.get('note') else '',
                                                                attributes(entry, None, S)))
                continue
            sign = spec.get('sign')
            md += ['- `%s`: from %s; %d edit%s, applied by the %s%s%s.%s' % (
                path, S['origin_text'](spec['origin']), len(spec['edits']), '' if len(spec['edits']) == 1 else 's',
                spec.get('applied_by', 'installer'),
                ' on targets whose platform_data has `%s`' % spec['when_target'] if spec.get('when_target') else '',
                ', then signed: ' + S['sign_text'](sign) if sign else '',
                attributes(entry, spec, S))]
            for n, e in enumerate(spec['edits'], 1):
                line = '  %d. `%s`: %s' % (n, e['id'], S['edit_summary'](e).replace('|', '/'))
                if e.get('kind') == 'literal' or (e.get('op') == 'literal' and 'find' in e and 'replace' in e):
                    line += ', `%s` → `%s`' % (S['spaced'](S['hexbytes'](e['find'])), S['spaced'](S['hexbytes'](e['replace'])))
                if e.get('asm'):
                    line += ' (`%s` → `%s`)' % (e['asm']['before'], e['asm']['after'])
                md += [line + '.', '     ' + sentence(e.get('reason', ''))]
                md += ['     - `%s`: %s' % (arg, why.rstrip('.').replace('|', '/') + '.')
                       for arg, why in e.get('arg_reasons', {}).items()]
        md.append('')
    md += ['## Not declared yet', '', ', '.join(others) if others else 'None.', '']
    return '\n'.join(md)


if __name__ == '__main__':
    if sys.argv[1:2] == ['path'] and len(sys.argv) == 3:
        print(directory(sys.argv[2], os.path.join(TOP, 'patches')))
        sys.exit(0)
    if sys.argv[1:2] in (['tracker'], ['catalog']) and len(sys.argv) <= 3:
        text = tracker() if sys.argv[1] == 'tracker' else catalog()
        if len(sys.argv) == 3:
            open(sys.argv[2], 'w').write(text)
        else:
            sys.stdout.write(text)
        sys.exit(0)
    if sys.argv[1:2] == ['packs'] and len(sys.argv) == 3:
        defs = load_packs()
        for n in detect_packs(sys.argv[2], defs):
            print('%-22s %-13s %s' % (n, defs[n]['phase'], ', '.join(defs[n].get('recipes', [])) or '-'))
        sys.exit(0)
    if sys.argv[1:2] == ['set'] and len(sys.argv) in (3, 4):
        text = ''.join(n + '\n' for n in generate(sys.argv[2]))
        if len(sys.argv) == 4:
            open(sys.argv[3], 'w').write(text)
        else:
            sys.stdout.write(text)
        sys.exit(0)
    if sys.argv[1:2] == ['digest'] and len(sys.argv) in (3, 4) and sys.argv[3:] in ([], ['--parts']):
        if sys.argv[3:]:
            print('\n'.join('%s %s' % kt for kt in digest_parts(sys.argv[2])))
        print(recipe_digest(sys.argv[2]))
        sys.exit(0)
    if sys.argv[1:2] == ['diff'] and len(sys.argv) == 4:
        try:
            lines = diff(sys.argv[2], sys.argv[3])
        except (ValueError, OSError) as e:
            sys.exit('patches.py: %s' % e)
        if lines:
            print('\n'.join(lines))
        sys.exit(0)
    if sys.argv[1:2] == ['manifest']:
        import runpy
        sys.exit(runpy.run_path(os.path.join(TOP, 'release', 'manifest.py'))['main'](sys.argv[2:]))
    if sys.argv[1:2] == ['explain'] and len(sys.argv) <= 3:
        try:
            print(explain(sys.argv[2] if len(sys.argv) == 3 else None))
        except (ValueError, OSError) as e:
            sys.exit('patches.py: %s' % e)
        sys.exit(0)
    if sys.argv[1:2] == ['check']:
        problems = check()
        print('\n'.join(problems) or 'patches: every patch follows the format')
        sys.exit(1 if problems else 0)
    if sys.argv[1:2] == ['matrix'] and set(sys.argv[2:]) <= {'--json', '--check'}:
        cells = matrix()
        print(json.dumps(cells, indent=1) if '--json' in sys.argv else matrix_text(cells))
        problems = matrix_problems(cells) if '--check' in sys.argv else []
        if problems:
            print('\n'.join(problems), file=sys.stderr)
        sys.exit(1 if problems else 0)
    if sys.argv[1:2] == ['release-gate']:
        problems = release_profile_problems(gate=True, names=sys.argv[2:] or None) + waiver_problems()
        print('\n'.join(problems) or 'release-gate: every release profile may ship')
        sys.exit(1 if problems else 0)
    if sys.argv[1:2] == ['proofs'] and len(sys.argv) == 3:
        print(proofs_text(sys.argv[2]))
        sys.exit(0)
    if sys.argv[1:2] == ['outputs']:
        import argparse
        ap = argparse.ArgumentParser(prog='patches.py outputs')
        ap.add_argument('--overlays', action='append', required=True, metavar='DIR', help='a materialize.py --out')
        ap.add_argument('--golden', default='26B131'); ap.add_argument('--donor', default='25G342')
        ap.add_argument('--recipe', action='append', default=[], metavar='NAME',
                        help='a recipe of the materialised plan with no file in the folders (no declarations)')
        ap.add_argument('--write', action='store_true', help='write release/proof-outputs.json')
        ap.add_argument('--merge', action='store_true',
                        help='with --write: merge into existing release/proof-outputs.json instead of replacing it')
        ap.add_argument('--backfill-from', metavar='COMMIT',
                        help='also compute the outputs of COMMIT\'s recipes (its digests, this tree\'s split into '
                             'target steps) and add each to the proven_on entries proving that digest')
        ap.add_argument('--base-overlays', action='append', metavar='DIR',
                        help='with --backfill-from: materialize.py output made at COMMIT (default: --overlays)')
        ap.add_argument('--carry-from-image', metavar='TREES@COMMIT',
                        help='overlays.py tree listings of an image built from COMMIT: a proof of COMMIT\'s digest '
                             'gets today\'s output where every installed file of it equals the image\'s')
        ap.add_argument('--refresh', action='store_true',
                        help='with --backfill-from: also replace an output computed before (the recipe has since '
                             'lost or gained its target step, which the output covers)')
        a = ap.parse_args(sys.argv[2:])
        import subprocess
        try:
            outs = compute_outputs(a.overlays, a.golden, a.donor, also=a.recipe)
            if a.backfill_from:
                import tarfile, tempfile, io
                raw = subprocess.run(['git', '-C', TOP, 'archive', '--format=tar', a.backfill_from], capture_output=True,
                                     check=True).stdout
                steps = {n: 'target_step' in read_json(os.path.join(directory(n, os.path.join(TOP, 'patches')),
                                                                     'patch.json'))
                         for n in patch_names(os.path.join(TOP, 'patches'))
                         if os.path.isfile(os.path.join(TOP, 'patches', n, 'patch.json'))}
                with tempfile.TemporaryDirectory(prefix='patches-outputs-') as tmp:
                    with tarfile.open(fileobj=io.BytesIO(raw)) as t:
                        t.extractall(tmp, filter='data')
                    old = compute_outputs(a.base_overlays or a.overlays, a.golden, a.donor,
                                          os.path.join(tmp, 'patches'), tmp, steps, a.recipe)
                for n, how in backfill({n: e for n, e in old.items() if n in outs}, refresh=a.refresh):
                    print('backfilled %s: proof of %s gets output %s' % (n, how[:12], old[n]['output'][:12]))
                for n, how in backfill_waivers({n: e for n, e in old.items() if n in outs}, refresh=a.refresh):
                    print('backfilled %s: waiver of %s gets output %s' % (n, how[:12], old[n]['output'][:12]))
        except (ValueError, OSError, KeyError, subprocess.CalledProcessError) as e:
            sys.exit('patches.py outputs: %s' % e)
        for n, e in sorted(outs.items()):
            print('%-36s digest %s output %s' % (n, e['digest'][:12], e['output'][:12]))
        if a.carry_from_image:
            image, _, commit = a.carry_from_image.partition('@')
            for n, how in image_carry(outs, image, commit):
                print('carried %s: %s' % (n, how))
        if a.write:
            recipes = dict(read_json(OUTPUTS).get('recipes', {})) if a.merge and os.path.isfile(OUTPUTS) else {}
            recipes.update({n: {k: e[k] for k in ('digest', 'output')} for n, e in outs.items()})
            record = dict(format=OUTPUT_FORMAT, made_from=dict(golden=a.golden, donor=a.donor),
                          note='made by patches.py outputs from materialize.py output; never edited by hand',
                          recipes=recipes)
            open(OUTPUTS, 'w').write(json.dumps(record, indent=1, sort_keys=True) + '\n')
        sys.exit(0)
    if sys.argv[1:2] == ['requires']:
        print(requires_table())
        sys.exit(0)
    if sys.argv[1:2] == ['digests']:
        try:
            print(' '.join('%s %s' % (n, recipe_digest(n)[:12]) for n in sys.argv[2:]))
        except (ValueError, OSError) as e:
            sys.exit('patches: %s' % e)
        sys.exit(0)
    args, locks, skip, out, rest, pack_arg = [], None, [], None, iter(sys.argv[2:]), None
    for a in rest:
        if a not in ('--locks', '--skip-optional', '--record', '--packs'):
            args.append(a)
            continue
        value = next(rest, None)
        if value is None:
            sys.exit(__doc__)
        if a == '--locks':
            locks = [d for d in value.split(':') if d]
        elif a == '--skip-optional':
            skip.append(value)
        elif a == '--packs':
            pack_arg = value
        else:
            out = value
    if sys.argv[1:2] != ['plan'] or len(args) != 3 or any(a.startswith('--') for a in args):
        sys.exit(__doc__)
    try:
        record = {}
        selected = None if pack_arg is None else detect_packs(args[1]) if pack_arg == 'auto' else pack_arg.split(',')
        for stage, name, inputs in plan(*args, locks=locks if locks is not None else default_locks(args[2].rpartition('/')[2]),
                                        skip=skip, record=record, packs=selected):
            print(' '.join([stage, name] + inputs))
        if out:
            open(out, 'w').write(json.dumps(dict(record, skip_optional=skip), indent=1, sort_keys=True) + '\n')
    except (ValueError, OSError, KeyError) as e:
        sys.exit('patches.py: %s' % e)
