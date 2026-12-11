#!/usr/bin/env python3.14
"""incremental: what an image build can take from an earlier build of the same assembly, and from where it must run.

  incremental.py plan PREVIOUS NEW [--points DIR] [--json]
  incremental.py show RECORD

resume_state and resume_plan (below) decide whether golden-run --resume may continue a build that failed at or after
its snapshot, and with what.

PREVIOUS is the earlier build: its record folder (store/runs/golden-*), its build.json, or the image repository it
committed (the newest committed record that names that repository, under store/runs). NEW is the record of the build
to make (a staged kit's record will do: golden-run --stage-kit records the same fingerprints). DIR holds the saved
points (default store/cache/golden-points).

golden-run records `fingerprints` in every build.json, from the staged kit, before the guest starts:
  base     what every step before the set's recipes reads: the assembly (less the keys that decide no byte), the
           rows that are not recipe inputs plus the recipe rows the base layers read (the Golden Gate payload, the
           kernel), the kit's small records (MANIFEST.txt, profile.json, target-data.json, optional.json), the
           assembler's code (SHARE/assembly-source), the staging code, and guest-config.json without the recipe lists
  recipes  per set entry, in set order: stage, name, staged folder, the staged code (the folder without inputs/,
           so the tools a make.sh copies in count) and each input row's identity (lock.py row_identity), or, for a
           row the recipe declares it reads only in part (patch.json "input_reads"), the digest of those parts

plan() compares the two: a different base is a full build; else the first set entry that differs is where the build
must start running again (an oclp-hook recipe: before it; a post recipe: before the snapshot, since every post runs
after it). A build starts from a saved point at or before that entry: the image as the builder left it just before a
recipe (or before the snapshot), with the volume UUIDs and records it needs (pipeline/stages/golden-image.py). A
point's key is a digest of the base and of every oclp-hook entry before it, so a point is used only when everything
that made it is what the new build would run up to there; anything else is a full build. Every step from the point
on runs as in a full build, in set order, from the same state, which is why the result is the full build's (proved
per change by comparing the two images; DESIGN in the fast-iteration item).
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import sys

TOP = Path(__file__).resolve().parent.parent
SCHEMA = 1
SNAPSHOT = 'snapshot'                  # the point after every oclp-hook recipe, before the snapshot and the posts
# Assembly keys that decide no byte of the image: where it is committed, the builder's scratch and disk checks, and
# which points to save.
NOT_CONTENT = frozenset({'repo', 'workspace_size_bytes', 'disk_need_gb', 'checkpoints'})
# The kit's small records the base layers or the staging decided (copied into every build record).
BASE_FILES = ('MANIFEST.txt', 'profile.json', 'target-data.json', 'optional.json', 'copy-hooks.py')
# Staging code whose output the kit holds only by row identity (the KDK expanded from its row, the Pythons).
STAGING = ('pipeline/stages/inputs.sh', 'pipeline/stages/weaken-dylibs.py')
# guest-config.json keys that list the set's recipes (compared per recipe instead) or only feed the posts.
CONFIG_RECIPE_KEYS = frozenset({'hooks', 'posts', 'declared'})
SKIP = frozenset({'__pycache__', '.DS_Store'})
CONFIG_ROW = re.compile(r'/inputs/([A-Za-z0-9_.+-]+)$')


class Refused(ValueError):
    """A record or declaration that cannot be planned from."""


def sha256(path):
    h = hashlib.sha256()
    with open(path, 'rb') as stream:
        for block in iter(lambda: stream.read(1 << 20), b''):
            h.update(block)
    return h.hexdigest()


def tree_digest(top, skip_top=()):
    """sha256 over TOP's relative names and contents (symbolic links by their text), leaving out caches and the
    top-level names SKIP_TOP. A file TOP is its own content."""
    top = Path(top)
    if top.is_symlink():
        return hashlib.sha256(('link ' + os.readlink(top)).encode()).hexdigest()
    if top.is_file():
        return sha256(top)
    h = hashlib.sha256()
    for folder, dirs, files in os.walk(top):
        rel = os.path.relpath(folder, top)
        links = [d for d in dirs if os.path.islink(os.path.join(folder, d))]
        dirs[:] = sorted(d for d in dirs if d not in SKIP and d not in links and not (rel == '.' and d in skip_top))
        for name in sorted(files + links):
            if name in SKIP or name.endswith('.pyc') or (rel == '.' and name in skip_top):
                continue
            path = os.path.join(folder, name)
            body = 'link ' + os.readlink(path) if os.path.islink(path) else sha256(path)
            h.update(('%s %s\n' % (os.path.normpath(os.path.join(rel, name)), body)).encode())
    return h.hexdigest()


def safe_part(part):
    return (isinstance(part, str) and part and not part.startswith('/') and '\\' not in part and '\0' not in part
            and '..' not in part.split('/') and os.path.normpath(part) == part.rstrip('/'))


def reads_problems(patch):
    """Problems with a patch.json's "input_reads": {ROW: [PART, ...]}, the only parts of input ROW (a folder row) the
    recipe reads; each ROW one of its "inputs", each PART a relative path inside the row (file or folder)."""
    reads = patch.get('input_reads')
    if reads is None:
        return []
    if not isinstance(reads, dict) or not reads:
        return ['input_reads must be an object {ROW: [PART, ...]}']
    bad = []
    for row, parts in sorted(reads.items()):
        if row not in patch.get('inputs', []):
            bad.append('input_reads names %s, which is not one of its inputs' % row)
        if not isinstance(parts, list) or not parts or not all(safe_part(p) for p in parts):
            bad.append('input_reads %s: a list of relative paths inside the row (no "..", no leading /)' % row)
        elif len(set(parts)) != len(parts):
            bad.append('input_reads %s: a part is listed twice' % row)
    return bad


def projection_digest(folder, parts):
    """sha256 over PARTS of the row folder FOLDER, each by its tree_digest ('missing' when absent)."""
    h = hashlib.sha256()
    for part in sorted(parts):
        path = Path(folder)/part
        body = tree_digest(path) if path.exists() or path.is_symlink() else 'missing'
        h.update(('%s %s\n' % (part.rstrip('/'), body)).encode())
    return h.hexdigest()


def input_reads(name, patches=TOP/'patches'):
    """The recipe NAME's "input_reads" ({} without one), refused when malformed."""
    path = Path(patches)/name/'patch.json'
    patch = json.loads(path.read_text()) if path.is_file() else {}
    bad = reads_problems(patch)
    if bad:
        raise Refused('%s: %s' % (name, '; '.join(bad)))
    return patch.get('input_reads', {})


UNPINNED = 'unpinned '


def row_identity(record, top=TOP, store=None):
    """What a recorded input row (golden-run's inputs.json entry: sha256, path) is: its sha256 column; for a '-' row a
    file's own sha256, or a folder of this checkout (release/host-tools/edit-engine) by its tree_digest. A '-' folder anywhere else
    (an unpacked tree in the store) is not hashed, which would be slow: it is "unpinned", and an entry that reads one
    always counts as changed."""
    sha, path = record['sha256'], Path(record['path'])
    if sha != '-':
        return sha
    if path.is_file():
        return sha256(path)
    real, repo = path.resolve(), Path(top).resolve()
    stores = [Path(store).resolve()] if store else []
    stores.append((Path(top)/'store').resolve())
    if path.is_dir() and real.is_relative_to(repo) and not any(real.is_relative_to(s) for s in stores):
        return 'tree ' + tree_digest(path)
    return UNPINNED + str(path)


def plan_rows(share):
    """[(stage, name, folder, [row, ...])] of SHARE/patches.txt, folder relative to SHARE (as inputs.sh stages it)."""
    rows = []
    for number, line in enumerate((Path(share)/'patches.txt').read_text().splitlines(), 1):
        parts = line.split()
        if len(parts) < 2:
            continue
        stage, name, inputs = parts[0], parts[1], parts[2:]
        rows.append((stage, name, '%s/%02d-%s' % ('hooks' if stage == 'oclp-hook' else 'post', number, name), inputs))
    return rows


def normalized_config(share, local=None):
    """guest-config.json without the recipe lists, with the build's own LOCAL folder (its workspace mount, which names
    the job) written as {local}; None when the kit has none."""
    path = Path(share)/'guest-config.json'
    if not path.is_file():
        return None
    text = path.read_text()
    if local:
        text = text.replace(json.dumps(str(local))[1:-1], '{local}')
    config = json.loads(text)
    return {k: v for k, v in config.items() if k not in CONFIG_RECIPE_KEYS}


def config_rows(config):
    """Recipe input rows the base layers read through guest-config.json (payload, kernel: .../inputs/ROW)."""
    found = set()

    def walk(value):
        if isinstance(value, dict):
            for v in value.values():
                walk(v)
        elif isinstance(value, list):
            for v in value:
                walk(v)
        elif isinstance(value, str):
            match = CONFIG_ROW.search(value)
            if match:
                found.add(match.group(1))
    walk(config or {})
    return found


def canonical(value):
    return hashlib.sha256(json.dumps(value, sort_keys=True, separators=(',', ':')).encode()).hexdigest()


def fingerprints(share, input_records, assembly, local=None, store=None, top=TOP, patches=None):
    """The build's fingerprints (module docstring) from its staged kit SHARE, its inputs.json records INPUT_RECORDS
    ({row: {sha256, path}}), its ASSEMBLY (the recipe dict) and the guest's LOCAL folder."""
    share, top = Path(share), Path(top)
    store = Path(store) if store else (top/'store').resolve()
    patches = Path(patches) if patches else top/'patches'
    rows = plan_rows(share)
    recipe_rows = {r for *_, ins in rows for r in ins}
    config = normalized_config(share, local)
    base_rows = (set(input_records) - recipe_rows) | (config_rows(config) & recipe_rows)
    missing = sorted(r for r in base_rows | recipe_rows if r not in input_records)
    if missing:
        raise Refused('no input record for rows %s' % ', '.join(missing))
    identity = {r: row_identity(input_records[r], top, store) for r in sorted(base_rows | recipe_rows)}
    base = dict(assembly={k: v for k, v in sorted(assembly.items()) if k not in NOT_CONTENT},
                rows={r: identity[r] for r in sorted(base_rows)},
                files={n: sha256(share/n) for n in BASE_FILES if (share/n).is_file()},
                source=tree_digest(share/'assembly-source') if (share/'assembly-source').is_dir() else None,
                staging={p: sha256(top/p) for p in STAGING if (top/p).is_file()},
                config=canonical(config) if config is not None else None)
    recipes = []
    for stage, name, folder, ins in rows:
        reads = input_reads(name, patches)
        inputs = {}
        for r in ins:
            if r in reads:
                inputs[r] = 'reads %s' % projection_digest(input_records[r]['path'], reads[r])
            else:
                inputs[r] = identity[r]
        recipes.append(dict(stage=stage, name=name, folder=folder,
                            code=tree_digest(share/folder, skip_top=('inputs',)), inputs=inputs))
    return dict(schema=SCHEMA, base=base, recipes=recipes)


def point_names(fps):
    """The points a build of FPS can start from, in run order: before each oclp-hook recipe, then the snapshot."""
    return [r['name'] for r in fps['recipes'] if r['stage'] == 'oclp-hook'] + [SNAPSHOT]


def point_key(fps, name):
    """The key of the point before NAME (an oclp-hook recipe of FPS, or SNAPSHOT): the base and every oclp-hook
    entry before it. Two builds whose keys agree left the image in the same state there. None when an unpinned row
    (see row_identity) is read before it."""
    names = point_names(fps)
    if name not in names:
        raise Refused('no point %s: not an oclp-hook recipe of the set (points: %s)' % (name, ', '.join(names)))
    hooks = [r for r in fps['recipes'] if r['stage'] == 'oclp-hook']
    before = hooks if name == SNAPSHOT else hooks[:[r['name'] for r in hooks].index(name)]
    identities = list(fps['base']['rows'].values()) + [v for r in before for v in r['inputs'].values()]
    if any(v.startswith(UNPINNED) for v in identities):
        return None     # what an unpinned row holds is not known: no point after it is ever reused
    return canonical(dict(schema=fps['schema'], base=fps['base'], recipes=before))[:24]


def points(fps, assembly):
    """{name: key} of the points the ASSEMBLY's "checkpoints" asks the build to save ({} without it)."""
    names = assembly.get('checkpoints', [])
    if not isinstance(names, list) or not all(isinstance(n, str) for n in names) or len(set(names)) != len(names):
        raise Refused('assembly "checkpoints" must be a list of distinct recipe names or "%s"' % SNAPSHOT)
    return {n: point_key(fps, n) for n in names}


def saved_points(folder):
    """{key: point.json} of the points saved under FOLDER (FOLDER/KEY/point.json beside its target.img)."""
    out = {}
    for entry in sorted(Path(folder).glob('*/point.json')) if Path(folder).is_dir() else []:
        try:
            data = json.loads(entry.read_text())
        except ValueError:
            continue
        if data.get('key') == entry.parent.name and (entry.parent/'target.img').is_file():
            out[data['key']] = data
    return out


def base_differences(old, new):
    out = []
    for field in sorted(set(old) | set(new)):
        a, b = old.get(field), new.get(field)
        if a == b:
            continue
        if isinstance(a, dict) and isinstance(b, dict):
            keys = sorted(k for k in set(a) | set(b) if a.get(k) != b.get(k))
            out.append('%s: %s' % (field, ', '.join(keys)))
        else:
            out.append(field)
    return out


def entry_differences(old, new):
    """Why set entry NEW differs from OLD (the same position in the set), [] when it does not."""
    if old is None:
        return ['added']
    if new is None:
        return ['removed']
    out = [k for k in ('stage', 'name', 'folder', 'code') if old.get(k) != new.get(k)]
    rows = sorted(r for r in set(old['inputs']) | set(new['inputs']) if old['inputs'].get(r) != new['inputs'].get(r))
    unpinned = sorted(r for r, v in new['inputs'].items() if v.startswith(UNPINNED) and r not in rows)
    return out + ['row ' + r for r in rows] + ['row %s unpinned' % r for r in unpinned]


def plan(previous, fps, saved=()):
    """How to make the build of fingerprints FPS given the PREVIOUS build record (build.json as a dict) and the keys
    of the SAVED points: {mode: full | incremental | unchanged, reasons, changed, first_changed, restart, point, key,
    reused, runs}."""
    out = dict(mode='full', reasons=[], changed=[], first_changed=None, restart=None, point=None, key=None,
               reused=[], runs=[])
    old = previous.get('fingerprints')
    if previous.get('status') != 'committed':
        out['reasons'].append('the previous build did not commit an image (status %r)' % previous.get('status'))
    if not old:
        out['reasons'].append('the previous build recorded no fingerprints (it predates incremental builds)')
    elif old.get('schema') != fps['schema']:
        out['reasons'].append('fingerprint schema %r, this builder writes %r' % (old.get('schema'), fps['schema']))
    if previous.get('overlays') or previous.get('recipe', {}).get('overlays'):
        out['reasons'].append('the previous build installed overlays, which fingerprints do not cover yet: not planned incrementally')
    if out['reasons']:
        return out
    differ = base_differences(old['base'], fps['base'])
    differ += ['rows: %s unpinned' % r for r, v in sorted(fps['base']['rows'].items())
               if v.startswith(UNPINNED) and old['base']['rows'].get(r) == v]
    if differ:
        out['reasons'] += ['base: ' + d for d in differ]
        return out
    a, b = old['recipes'], fps['recipes']
    first = None
    for i in range(max(len(a), len(b))):
        why = entry_differences(a[i] if i < len(a) else None, b[i] if i < len(b) else None)
        if why:
            entry = b[i] if i < len(b) else a[i]
            out['changed'].append(dict(name=entry['name'], stage=entry['stage'], why=why))
            if first is None:
                first = i
    if first is None:
        out.update(mode='unchanged', reasons=['every fingerprint matches the previous build: its image is this build'])
        return out
    out['first_changed'] = out['changed'][0]['name']
    hooks = [r['name'] for r in b if r['stage'] == 'oclp-hook']
    entry = b[first] if first < len(b) else None
    restart = entry['name'] if entry and entry['stage'] == 'oclp-hook' else SNAPSHOT
    out['restart'] = restart
    names = point_names(fps)
    saved = set(saved)
    for name in reversed(names[:names.index(restart)+1]):
        key = point_key(fps, name)
        if key is not None and key in saved:
            out.update(mode='incremental', point=name, key=key)
            break
    if out['mode'] == 'full':
        out['reasons'].append('no saved point at or before %s (the first change: %s)' % (restart, out['first_changed']))
        return out
    at = len(hooks) if out['point'] == SNAPSHOT else hooks.index(out['point'])
    out['reused'] = hooks[:at]
    out['runs'] = hooks[at:] + [SNAPSHOT] + [r['name'] for r in b if r['stage'] == 'post']
    out['reasons'].append('first change %s; starts from the saved point before %s' % (out['first_changed'], out['point']))
    return out


# golden-image.py's AFTER_SNAPSHOT: the steps a build that failed after its snapshot continues at (golden-run --resume).
AFTER_SNAPSHOT = ('posts', 'efi-bundle')
# Assembly source files (golden-run's assembly-source) that only the steps before the posts run: a resume refuses when
# they changed. The rest of the assembler is replaced by this checkout's (a fixed post or posts() is what runs).
BEFORE_POSTS_SOURCES = ('golden-layout.py', 'golden-pristine.sh', 'tahoe-donors/')
POST_STEP = ('overlay ', 'post ')


def manifest_digests(text):
    """{recipe: digest prefix} of a kit's MANIFEST.txt line "set NAME: RECIPE DIGEST ..." (inputs.sh)."""
    line = next((l for l in text.splitlines() if l.startswith('set ') and ': ' in l), None)
    if line is None:
        raise Refused('the kit\'s MANIFEST.txt has no "set" line with the recipes\' digests')
    words = line.split(': ', 1)[1].split()
    if len(words) % 2:
        raise Refused('the kit\'s MANIFEST.txt "set" line is not RECIPE DIGEST pairs')
    return dict(zip(words[::2], words[1::2]))


def log_steps(text):
    """The STEP names of a guest golden.log, in order."""
    return [line[5:].strip() for line in text.splitlines() if line.startswith('STEP ')]


def _set_rows(lines):
    return [line.split()[:2] for line in lines if line.strip()]


def resume_state(failed, guest, steps_in_log, layers, posts):
    """Where the failed build FAILED (its build.json) stopped, when it can resume: {resume_at (an AFTER_SNAPSHOT step),
    failed_step (the post step, or the step, that did not complete), kept (the post steps that did)}; else Refused.
    GUEST is the guest's record (the job's work/build.json, exported when the job ended; None when it did not),
    STEPS_IN_LOG the STEP names of its golden.log, LAYERS golden-image.py's step names in order, POSTS the set's post
    recipes (an oclp-hook recipe's files are an "overlay NAME" step too)."""
    if failed.get('status') != 'failed':
        raise Refused('the build did not fail (status %r): nothing to resume' % failed.get('status'))
    base = [s for s in steps_in_log if s in layers]
    if guest is None:
        last = base[-1] if base else None
        if last is None or layers.index(last) < layers.index('snapshot'):
            raise Refused('the guest job did not end, so its record was not exported; its log stops in step %s '
                          '(last: %s), before the snapshot. --resume continues only a build that failed at or after '
                          'its snapshot: build it again' % (last, steps_in_log[-1] if steps_in_log else 'none'))
        raise Refused('the guest job did not end (stopped or interrupted in step %s), so its record of the snapshot and '
                      'the posts was not exported: nothing to check a resume against' % last)
    if guest.get('status') != 'failed':
        raise Refused('the guest\'s record says %r, not failed' % guest.get('status'))
    steps = guest.get('steps') or []
    done = {row['name'] for row in steps if row.get('complete')}
    first = next((name for name in layers if name not in done), None)
    if first is None:
        raise Refused('every step completed (the guest failed in its cleanup): capture it with --capture-record')
    if first not in AFTER_SNAPSHOT:
        raise Refused('the build stopped in step %s, before its snapshot completed; --resume continues only a build '
                      'that failed at or after its snapshot (in %s): build it again'
                      % (first, ' or '.join(AFTER_SNAPSHOT)))
    commands = guest.get('commands') or []
    if not isinstance(guest.get('snapshot'), dict) and not any(
            c.get('command', [])[:1] == ['bless'] and '--create-snapshot' in c.get('command', [])
            and c.get('returncode') == 0 for c in commands):
        raise Refused('the guest completed step snapshot but recorded no snapshot')
    items = {prefix + name for name in posts for prefix in POST_STEP}
    kept = [row['name'] for row in steps if row['name'] in items and row.get('complete')]
    started = [row['name'] for row in steps if row['name'] in items and not row.get('complete')]
    return dict(resume_at=first, failed_step=started[0] if started else first, kept=kept)


def resume_plan(failed, guest, steps_in_log, layers, old, now):
    """How golden-run --resume continues the failed build FAILED, or Refused with every reason. FAILED, GUEST,
    STEPS_IN_LOG and LAYERS as for resume_state. OLD is what the failed build staged: set (its patches.txt lines),
    digests ({recipe: digest prefix}: MANIFEST.txt's, or what the resume it continues staged), rows (inputs.json:
    {row: {sha256, path}}). NOW is what this checkout would stage: assembly_sha256 (None when the assembly is not in
    it), set, digests, rows ({row: {sha256, path}}, a missing row absent), sources ({assembly-source path: sha256} of
    the files this checkout makes), staging ({path: sha256}, STAGING), before_posts_changed (checkout paths that made
    what the steps before the posts installed and changed since the failed build's commit) and post_problems ({post
    recipe: [why its change cannot be staged again]}, for each post whose digest changed).

    A build resumes only when it stopped at or after the snapshot (resume_state) and everything before the posts is
    what this checkout would build: the assembly, the set, every input row, every oclp-hook recipe's digest, the
    staging code, BEFORE_POSTS_SOURCES and before_posts_changed. A post recipe may have changed when it did not
    complete in the failed run and its change can be staged again. Returns {resume_at, failed_step, kept, runs
    (the posts that run, then efi-bundle), changed_posts, replaced_sources ({assembly-source path: [old, new]})}."""
    old_set = _set_rows(old['set'])
    where = resume_state(failed, guest, steps_in_log, layers, [n for st, n in old_set if st == 'post'])
    first, failed_step, kept = where['resume_at'], where['failed_step'], where['kept']
    problems = []
    for path in now.get('before_posts_changed', []):
        problems.append('%s changed since the failed build\'s commit; it made what the steps before the posts installed'
                        % path)
    if now.get('assembly_sha256') != failed.get('recipe_sha256'):
        problems.append('the assembly changed (or this checkout has no assembly file with its sha256 %s)'
                        % failed.get('recipe_sha256'))
    new_set = _set_rows(now['set'])
    if old_set != new_set or [l for l in old['set'] if l.strip()] != [l for l in now['set'] if l.strip()]:
        problems.append('the set changed: the failed build staged %s; this checkout plans %s'
                        % (' '.join(n for _, n in old_set), ' '.join(n for _, n in new_set)))
    for row in sorted(set(old['rows']) | set(now['rows'])):
        a, b = old['rows'].get(row) or {}, now['rows'].get(row) or {}
        if (a.get('sha256'), a.get('path')) != (b.get('sha256'), b.get('path')):
            problems.append('input row %s changed' % row)
    old_staging = ((failed.get('fingerprints') or {}).get('base') or {}).get('staging') or {}
    for path in sorted(set(old_staging) | set(now.get('staging', {}))):
        if old_staging.get(path) != now.get('staging', {}).get(path):
            problems.append('staging code %s changed' % path)
    recorded = failed.get('source_files') or {}
    replaced = {}
    for rel in sorted(set(recorded) | set(now['sources'])):
        if rel not in now['sources']:
            continue        # not made from this checkout (the ESP, the hardware tools, fl): kept as staged
        a, b = recorded.get(rel), now['sources'][rel]
        if a == b:
            continue
        if rel.startswith(BEFORE_POSTS_SOURCES):
            problems.append('%s changed, which runs before the posts' % rel)
        else:
            replaced[rel] = [a, b]
    stage = {n: st for st, n in old_set}
    changed = [n for _, n in old_set if old['digests'].get(n) != now['digests'].get(n)]
    for name in changed:
        why = 'digest %s -> %s' % (old['digests'].get(name), now['digests'].get(name))
        if stage[name] != 'post':
            problems.append('%s recipe %s changed (%s): it runs before the posts' % (stage[name], name, why))
        elif POST_STEP[1] + name in kept or (POST_STEP[0] + name in kept and failed_step != POST_STEP[1] + name):
            # only the failed post's own step runs again; its overlay files, kept, are checked by post_problems
            problems.append('post %s changed (%s) but ran in the failed build, whose result is kept' % (name, why))
        else:
            problems += ['post %s: %s' % (name, p) for p in now['post_problems'].get(name, ['its change was not checked'])]
    if problems:
        raise Refused('this checkout would not build what the failed build made before its posts:\n  '
                      + '\n  '.join(problems))
    posts = [n for st, n in old_set if st == 'post']
    if first == 'efi-bundle':
        remaining = []
    elif failed_step.startswith(POST_STEP):     # the post that stopped, then every one after it
        remaining = posts[posts.index(failed_step.split(' ', 1)[1]):]
    else:
        remaining = posts
    return dict(resume_at=first, failed_step=failed_step, kept=kept, runs=remaining + ['efi-bundle'],
                changed_posts=[n for n in changed if stage[n] == 'post'], replaced_sources=replaced)


def render_resume(plan):
    return '\n'.join(['resume plan: continue at %s (the failed build stopped in %s)' % (plan['resume_at'], plan['failed_step']),
                      '  kept:    %s' % (', '.join(plan['kept']) or '(no post step)'),
                      '  runs:    %s' % ', '.join(plan['runs']),
                      '  changed: %s' % (', '.join(plan['changed_posts']) or '(no post recipe)'),
                      '  replaced assembler files: %s' % (', '.join(sorted(plan['replaced_sources'])) or '(none)')])


def read_record(path):
    """(folder, build.json dict) of a record folder or its build.json."""
    path = Path(path)
    if path.is_dir() and (path/'build.json').is_file():
        path = path/'build.json'
    if path.name != 'build.json' or not path.is_file():
        raise Refused('%s is no build record (a folder with build.json, or the build.json)' % path)
    return path.parent, json.loads(path.read_text())


def previous_record(path, runs=None):
    """(folder, build.json) of PATH: a build record, or an image repository (its image.json beside image.manifest),
    whose newest committed record under RUNS (default store/runs) names it as its repository."""
    path = Path(path)
    if not (path/'image.json').is_file():
        return read_record(path)
    repository = path.resolve()
    runs = Path(runs) if runs else TOP/'store/runs'
    found = []
    for build in runs.glob('*/build.json'):
        try:
            data = json.loads(build.read_text())
        except (OSError, ValueError):
            continue
        if data.get('status') == 'committed' and data.get('repository') and \
                Path(data['repository']).resolve() == repository:
            found.append((build.stat().st_mtime, build.parent.name, build.parent, data))
    if not found:
        raise Refused('no committed build record under %s names the image repository %s' % (runs, repository))
    _, _, folder, data = max(found, key=lambda f: (f[0], f[1]))
    return folder, data


def render(result):
    lines = ['incremental plan: %s' % result['mode']]
    if result['mode'] == 'incremental':
        lines.append('  start from the point before %s (key %s)' % (result['point'], result['key']))
        lines.append('  reused: %s' % (', '.join(result['reused']) or '(no recipe)'))
        lines.append('  runs:   %s' % ', '.join(result['runs']))
    for change in result['changed']:
        lines.append('  changed %s %s: %s' % (change['stage'], change['name'], ', '.join(change['why'])))
    for reason in result['reasons']:
        lines.append('  ' + reason)
    return '\n'.join(lines)


def main(argv=None):
    parser = argparse.ArgumentParser(prog='incremental.py', description=__doc__,
                                     formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = parser.add_subparsers(dest='command', required=True)
    p = sub.add_parser('plan', help='how a build of NEW starts from PREVIOUS')
    p.add_argument('previous', type=Path); p.add_argument('new', type=Path)
    p.add_argument('--points', type=Path, default=TOP/'store/cache/golden-points')
    p.add_argument('--runs', type=Path)
    p.add_argument('--json', action='store_true')
    s = sub.add_parser('show', help='a record\'s fingerprints and points')
    s.add_argument('record', type=Path)
    a = parser.parse_args(argv)
    try:
        if a.command == 'show':
            _, data = read_record(a.record)
            print(json.dumps(dict(fingerprints=data.get('fingerprints'), points=data.get('points')), indent=1))
            return 0
        _, previous = previous_record(a.previous, a.runs)
        _, new = read_record(a.new)
        if not new.get('fingerprints'):
            raise Refused('%s recorded no fingerprints' % a.new)
        result = plan(previous, new['fingerprints'], saved_points(a.points))
    except Refused as error:
        print('incremental.py: %s' % error, file=sys.stderr)
        return 2
    print(json.dumps(result, indent=1) if a.json else render(result))
    return 0


if __name__ == '__main__':
    sys.exit(main())
