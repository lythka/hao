"""Edit-spec format 1: load, validate and describe one declared file edit (patches/NAME/edits/*.json).

Self-contained (standard library only, no sibling imports) so pipeline/patches.py can load it with runpy under
python -I. The format is documented in src/host-tools/edit-engine/README.md.
"""
import json
import re

FORMAT = 1
FORMATS = (1, 2)
FORMAT2_KINDS = ('bytes', 'doc', 'splice', 'late')
HOLDS = ('ours', 'derived')
ORIGINS = ('apple', 'tahoe', 'oclp', 'hao', 'ventura')   # ventura: Apple's macOS 13 files, extracted by the builder
APPLIED_BY = ('installer', 'opencore', 'kext:IntelCommpage')
PRESERVE = {'identifier', 'entitlements', 'requirements', 'flags', 'runtime'}
KINDS = ('literal', 'matcher', 'op')
# Ops the engine applies, with their argument types and required arguments.
OPS = {
    'macho.add-dylib': ({'path': str, 'weak': bool, 'timestamp': int, 'current_version': int, 'compat_version': int},
                        {'path'}),
    'macho.set-install-name': ({'path': str}, {'path'}),
    'macho.weaken-dylib': ({'path': str}, {'path'}),
    'macho.set-info-plist': ({'xml': str}, {'xml'}),
    'plist.set': ({'key': list, 'value': object}, {'key', 'value'}),
    'text.insert': ({'after': str, 'text': str, 'unless_present': str}, {'after', 'text'}),
}
# Ops that are declared here but carried out by their own tool; the engine refuses to apply them.
EXTERNAL_OPS = {
    'metallib.rewrite': 'src/cache/metallib',
    'kc.link': "Tahoe's kmutil",
    'cryptex.build': 'the cryptex builder',
    'hao.embed-stub': 'the hao-runtime installer',
    'hao.stamp': "the hao-runtime row's stamp_identity.py, against the target's linked BootKC",
    'kc.bind': "src/kernel/kc-binder, against the target's linked BootKC",
    'opencore.kernel-add': 'the tool it names, in OpenCore\'s config.plist',
    'opencore.kernel-patch': 'the tool it names, in OpenCore\'s config.plist',
    'opencore.set': 'the tool it names, in OpenCore\'s config.plist',
}
# The arguments of the external ops that describe a change of OpenCore's config.plist an edit by key cannot say (a list
# entry by bundle, a data value, a value computed on the target): {op: (types, required)}. "tool" is the repository file
# that makes it, so every such change names its code.
EXTERNAL_ARGS = {
    # add ENTRY (or every entry WHEN and ENTRIES describe) at the end or AFTER a bundle, or set ENABLED of BUNDLES
    'opencore.kernel-add': ({'tool': str, 'bundles': list, 'entry': dict, 'enabled': bool, 'after': str, 'when': str},
                            {'tool', 'bundles'}),
    'opencore.kernel-patch': ({'tool': str, 'comment': str, 'identifier': str, 'kernel_collection': str, 'when': str},
                              {'tool', 'comment', 'identifier'}),
    # KEYS ("Misc.BlessOverride") set to VALUE, or to what VALUE_FROM says when the tool computes it
    'opencore.set': ({'tool': str, 'keys': list, 'value': object, 'value_from': str, 'when': str}, {'tool', 'keys'}),
}
# Installed paths an external op reads on the target, by argument name: the file can only be made after those exist
# there, so the materialiser lists them as what the deferred step comes after.
EXTERNAL_INPUTS = {'hao.stamp': ('kernel_collection',), 'kc.bind': ('kernel_collection',),
                   'opencore.kernel-patch': ('kernel_collection',)}
SIGN_KEYS = {'mode', 'identifier', 'preserve', 'entitlements_from', 'slice', 'layout'}
TOP_KEYS = {'format', 'path', 'arch', 'origin', 'applied_by', 'when_target', 'edits', 'sign', 'expect',
            'kind', 'holds', 'holds_why', 'late', 'results', 'notes'}
COMMON_KEYS = {'id', 'kind', 'reason', 'evidence', 'asm'}
KIND_KEYS = {
    'literal': {'find', 'replace', 'mask', 'replace_mask', 'count', 'at', 'base', 'limit', 'section'},
    'matcher': {'fn', 'resolved'},
    'op': {'op', 'args', 'arg_reasons'},
}
# plist keys whose string value is a list of boot arguments: each argument needs its own reason (arg_reasons).
ARG_LIST_KEYS = {'boot-args'}
ID = re.compile(r'[a-z0-9][a-z0-9-]*\Z')
DATA_KEY = re.compile(r'[a-z][a-z0-9_]*\Z')     # a key of a target's platform_data (pipeline/targets/*.json)
SHA = re.compile(r'[0-9a-f]{64}\Z')
FN = re.compile(r'[A-Za-z0-9_./-]+\.py:[A-Za-z_][A-Za-z0-9_]*\Z')


def load(path):
    with open(path) as f:
        return json.load(f)


def hexbytes(text):
    """'B0 01 0f' -> b'\\xb0\\x01\\x0f'. Whitespace is ignored; anything else must be hex digit pairs."""
    if not isinstance(text, str):
        raise ValueError('expected a hex string, got %r' % (text,))
    clean = re.sub(r'\s+', '', text)
    if not clean or len(clean) % 2 or not re.fullmatch(r'[0-9A-Fa-f]+', clean):
        raise ValueError('not hex bytes: %r' % text)
    return bytes.fromhex(clean)


def offset(value):
    """A file offset written as an integer or a "0x..." string."""
    if isinstance(value, bool):
        raise ValueError('not an offset: %r' % (value,))
    if isinstance(value, int) and value >= 0:
        return value
    if isinstance(value, str) and re.fullmatch(r'0x[0-9A-Fa-f]+', value):
        return int(value, 16)
    raise ValueError('not an offset (integer or "0x..."): %r' % (value,))


def spaced(data):
    return ' '.join('%02X' % b for b in data)


def _relative_path(p):
    return isinstance(p, str) and p and not p.startswith('/') and '\0' not in p and '..' not in p.split('/')


def validate(spec):
    """Problems with SPEC, one string each (empty: it follows format 1)."""
    bad = []
    if not isinstance(spec, dict):
        return ['spec must be a JSON object']
    unknown = set(spec) - TOP_KEYS
    if unknown:
        bad.append('unknown keys %s' % ', '.join(sorted(unknown)))
    if spec.get('format') not in FORMATS:
        bad.append('format must be 1 or 2')
    if spec.get('format') == 2:
        if spec.get('kind') not in FORMAT2_KINDS:
            bad.append('format 2 kind must be one of %s' % ', '.join(FORMAT2_KINDS))
        if 'holds' in spec and spec['holds'] not in HOLDS:
            bad.append('holds must be one of %s' % ', '.join(HOLDS))
        if 'late' in spec and (not isinstance(spec['late'], dict) or not isinstance(spec['late'].get('name'), str)):
            bad.append('late must be {"name": ..., "args": {...}}')
        if 'results' in spec:
            res = spec['results']
            if not isinstance(res, dict) or not all(
                    SHA.match(k) and isinstance(v, dict) and SHA.match(str(v.get('sha256', '')))
                    for k, v in res.items()):
                bad.append('results maps input sha256 to {"sha256": ..., "size": ...}')
        if 'notes' in spec and (not isinstance(spec['notes'], list) or not all(isinstance(n, str) for n in spec['notes'])):
            bad.append('notes must be a list of strings')
    if not _relative_path(spec.get('path')):
        bad.append('path must be a relative path on the installed system')
    if 'arch' in spec and spec['arch'] != 'x86_64':
        bad.append('arch must be "x86_64"')
    origin = spec.get('origin')
    if not isinstance(origin, dict) or origin.get('kind') not in ORIGINS:
        bad.append('origin must be an object whose kind is one of %s' % ', '.join(ORIGINS))
    elif set(origin) - {'kind', 'name', 'row', 'note'} or not all(isinstance(v, str) for v in origin.values()):
        bad.append('origin takes kind, name, row and note (strings)')
    if spec.get('applied_by', 'installer') not in APPLIED_BY:
        bad.append('applied_by must be one of %s' % ', '.join(APPLIED_BY))
    if 'when_target' in spec and not (isinstance(spec['when_target'], str) and DATA_KEY.match(spec['when_target'])):
        bad.append('when_target must name a platform_data key of the target (lower-case letters, digits and _)')
    sign = spec.get('sign')
    if sign is not None and (not isinstance(sign, dict) or sign.get('mode') != 'adhoc'
                             or set(sign) - SIGN_KEYS
                             or not isinstance(sign.get('identifier', ''), str)
                             or not isinstance(sign.get('preserve', []), list)
                             or set(sign.get('preserve', [])) - PRESERVE
                             or ('identifier' in sign and 'identifier' in sign.get('preserve', []))
                             or ('slice' in sign and (sign['slice'] != 'x86_64' or spec.get('arch') != 'x86_64'))
                             or sign.get('layout', 'builder') not in ('builder', 'host')):
        bad.append('sign must be null or {"mode": "adhoc", "identifier": NAME | "preserve": [%s], '
                   '"entitlements_from": SOURCE, "slice": "x86_64", "layout": "host"} (not both an identifier and '
                   'preserving it; "slice" signs that one slice of a universal file, for an "arch": "x86_64" spec; '
                   '"layout": "host" keeps the host codesign\'s tight signature, for a file whose pinned bytes a host '
                   'producer made; the default is the builder VM\'s layout)'
                   % ', '.join(sorted(PRESERVE)))
    elif sign is not None and 'entitlements_from' in sign:
        bad += entitlements_problems(sign)
    expect = spec.get('expect', {})
    if not isinstance(expect, dict) or not all(SHA.match(k) and isinstance(v, str) and SHA.match(v)
                                               for k, v in expect.items()):
        bad.append('expect maps an input sha256 to the output sha256 (lower-case hex)')
    edits = spec.get('edits')
    if not isinstance(edits, list) or not edits:
        bad.append('edits must be a non-empty list')
        return bad
    seen, plist_ops, byte_edits = set(), 0, 0
    for i, e in enumerate(edits, 1):
        where = 'edit %d' % i
        if not isinstance(e, dict):
            bad.append('%s: must be an object' % where)
            continue
        eid = e.get('id')
        if not (isinstance(eid, str) and ID.match(eid)):
            bad.append('%s: id must be lower-case letters, digits and -' % where)
        else:
            where = eid
            if eid in seen:
                bad.append('%s: duplicate id' % eid)
            seen.add(eid)
        kind = e.get('kind')
        if kind not in KINDS:
            bad.append('%s: kind must be one of %s' % (where, ', '.join(KINDS)))
            continue
        unknown = set(e) - COMMON_KEYS - KIND_KEYS[kind]
        if unknown:
            bad.append('%s: unknown keys %s' % (where, ', '.join(sorted(unknown))))
        if not (isinstance(e.get('reason'), str) and e['reason'].strip()):
            bad.append('%s: reason is required' % where)
        if 'evidence' in e and not isinstance(e['evidence'], str):
            bad.append('%s: evidence must be a string' % where)
        asm = e.get('asm')
        if asm is not None and (not isinstance(asm, dict) or set(asm) != {'before', 'after'}
                                or not all(isinstance(v, str) for v in asm.values())):
            bad.append('%s: asm must be {"before": TEXT, "after": TEXT}' % where)
        if kind == 'literal':
            byte_edits += 1
            bad += ['%s: %s' % (where, p) for p in _literal_problems(e)]
        elif kind == 'matcher':
            byte_edits += 1
            bad += ['%s: %s' % (where, p) for p in _matcher_problems(e)]
        else:
            op = e.get('op')
            if op == 'plist.set':
                plist_ops += 1
            elif op not in EXTERNAL_OPS:     # an external op is carried out by its own tool, never by the engine
                byte_edits += 1
            bad += ['%s: %s' % (where, p) for p in _op_problems(e)]
    if plist_ops and byte_edits:
        bad.append('plist.set edits cannot be mixed with byte edits in one spec')
    return bad


def target_skip(spec, platform_data):
    """Why SPEC is skipped on a target whose platform_data is PLATFORM_DATA (a dict), or None when it applies. A spec
    without when_target applies everywhere; one with it applies only when the target's platform_data has that key.
    PLATFORM_DATA None means the target is not known: a spec with when_target cannot be decided then (ValueError)."""
    key = spec.get('when_target')
    if key is None:
        return None
    if platform_data is None:
        raise ValueError('%s applies only to targets whose platform_data has %s, and no target was given'
                         % (spec.get('path'), key))
    return None if key in platform_data else 'the target has no platform_data %s' % key


def load_platform_data(path=None, target=None):
    """A target's platform_data: from PATH (a JSON object, as hooks get it in HAO_TARGET_DATA) or from TARGET (a
    pipeline/targets/*.json, its "platform_data", {} when it has none). None when neither is given."""
    if path is not None:
        data = load(path)
    elif target is not None:
        data = load(target).get('platform_data', {})
    else:
        return None
    if not isinstance(data, dict):
        raise ValueError('platform data must be a JSON object, not %s' % type(data).__name__)
    return data


def entitlements_problems(sign):
    """Problems with SIGN's entitlements_from: {"kind": apple|tahoe|oclp|ventura, "path": RELATIVE} (that layer's
    file at PATH: the layer as it was before any recipe) or {"kind": "hao", "row": INPUT_ROW, "source": RELATIVE}
    (a file inside an input row; the row itself when it is a file). Either may carry a "note"."""
    src = sign['entitlements_from']
    if 'entitlements' in sign.get('preserve', []):
        return ["sign: entitlements_from and preserving the input's entitlements exclude each other"]
    usage = ('sign: entitlements_from is {"kind": %s, "path": RELATIVE} (a layer\'s file) or {"kind": "hao", '
             '"row": ROW, "source": RELATIVE} (a file in an input row)' % '|'.join(o for o in ORIGINS if o != 'hao'))
    if not isinstance(src, dict) or src.get('kind') not in ORIGINS or not all(isinstance(v, str) for v in src.values()):
        return [usage]
    keys = set(src) - {'note'}
    if keys == {'kind', 'path'} and src['kind'] != 'hao' and _relative_path(src['path']):
        return []
    if src['kind'] == 'hao' and keys in ({'kind', 'row'}, {'kind', 'row', 'source'}) and (
            'source' not in src or _relative_path(src['source'])):
        return []
    return [usage]


def _literal_problems(e):
    bad = []
    try:
        find, replace = hexbytes(e.get('find')), hexbytes(e.get('replace'))
    except ValueError as x:
        return ['find and replace must be hex bytes (%s)' % x]
    if len(find) != len(replace):
        bad.append('find and replace must be the same length')
    for key, length in (('mask', len(find)), ('replace_mask', len(replace))):
        if key in e:
            try:
                if len(hexbytes(e[key])) != length:
                    bad.append('%s must be as long as %s' % (key, 'find' if key == 'mask' else 'replace'))
            except ValueError as x:
                bad.append('%s: %s' % (key, x))
    if 'mask' not in e and 'replace_mask' not in e and find == replace:
        bad.append('find and replace are the same')
    count = e.get('count', 1)
    if isinstance(count, bool) or not isinstance(count, int) or count < 1:
        bad.append('count must be a number >= 1')
    anchors = [k for k in ('at', 'base', 'section') if k in e]
    if len(anchors) != 1:
        bad.append('give exactly one of at (file offset), base (symbol) or section ("SEG,sect")')
    elif anchors == ['at']:
        try:
            offset(e['at'])
        except ValueError as x:
            bad.append(str(x))
        if count != 1:
            bad.append('at names one place; count must be 1')
    elif anchors == ['base']:
        if not (isinstance(e['base'], str) and e['base']):
            bad.append('base must be a symbol name')
        limit = e.get('limit')
        if isinstance(limit, bool) or not isinstance(limit, int) or limit < len(find):
            bad.append('base needs limit: how many bytes after the symbol to search (at least the find length)')
    else:
        if not (isinstance(e['section'], str) and re.fullmatch(r'[^,]{1,16},[^,]{1,16}', e['section'])):
            bad.append('section must be "SEGMENT,section"')
    if 'limit' in e and 'base' not in e:
        bad.append('limit only goes with base')
    return bad


def _matcher_problems(e):
    bad = []
    if 'fn' not in e and 'resolved' not in e:
        bad.append('a matcher needs fn (path.py:function) and/or resolved sites')
    if 'fn' in e and not (isinstance(e['fn'], str) and FN.match(e['fn']) and _relative_path(e['fn'].split(':')[0])):
        bad.append('fn must be "relative/path.py:function"')
    resolved = e.get('resolved', {})
    if not isinstance(resolved, dict):
        return bad + ['resolved maps an input sha256 to a list of sites']
    for sha, sites in resolved.items():
        if not SHA.match(sha):
            bad.append('resolved key %r is not a lower-case sha256' % sha)
        if not isinstance(sites, list) or not sites:
            bad.append('resolved %s: needs a non-empty list of sites' % sha[:12])
            continue
        for s in sites:
            try:
                if not isinstance(s, dict) or set(s) - {'at', 'before', 'after', 'reason'}:
                    raise ValueError('a site is {"at", "before", "after", "reason"}')
                offset(s['at'])
                if len(hexbytes(s['before'])) != len(hexbytes(s['after'])):
                    raise ValueError('before and after must be the same length')
            except (ValueError, KeyError) as x:
                bad.append('resolved %s: %s' % (sha[:12], x))
    return bad


def _op_problems(e):
    op, args = e.get('op'), e.get('args', {})
    if op in EXTERNAL_OPS and (op not in EXTERNAL_ARGS or not isinstance(args, dict)):
        return [] if isinstance(args, dict) else ['args must be an object']
    if op not in OPS and op not in EXTERNAL_ARGS:
        return ['op must be one of %s' % ', '.join(sorted(set(OPS) | set(EXTERNAL_OPS)))]
    types, required = OPS[op] if op in OPS else EXTERNAL_ARGS[op]
    if not isinstance(args, dict):
        return ['args must be an object']
    bad = []
    missing = required - set(args)
    if missing:
        bad.append('%s needs args %s' % (op, ', '.join(sorted(missing))))
    for k, v in args.items():
        if k not in types:
            bad.append('%s: unknown arg %s' % (op, k))
        elif types[k] is not object and (not isinstance(v, types[k]) or (types[k] is int and isinstance(v, bool))):
            bad.append('%s: %s must be %s' % (op, k, types[k].__name__))
    if op == 'text.insert' and (not args.get('after') or not args.get('text')):
        bad.append('text.insert: after and text must not be empty')
    if op in ('macho.add-dylib', 'macho.set-install-name', 'macho.weaken-dylib') and isinstance(args.get('path'), str) and not args['path'].startswith('/'):
        bad.append('%s: path must be absolute' % op)
    if op == 'macho.set-info-plist' and isinstance(args.get('xml'), str) and not args['xml'].startswith(('<?xml', '<!DOCTYPE', '<plist')):
        bad.append('macho.set-info-plist: xml must be XML plist text')
    if op in EXTERNAL_ARGS:
        if not _relative_path(args.get('tool')):
            bad.append('%s: tool is a file of the repository' % op)
        for k in ('bundles', 'keys'):
            if k in args and (not args[k] or not all(isinstance(v, str) and v for v in args[k])):
                bad.append('%s: %s is a non-empty list of strings' % (op, k))
        if op == 'opencore.kernel-add' and ('entry' in args) == ('enabled' in args):
            bad.append('opencore.kernel-add: give entry (bundles are added) or enabled (bundles already there)')
        if op == 'opencore.set' and ('value' in args) == ('value_from' in args):
            bad.append('opencore.set: give value, or value_from when the tool computes it')
        return bad
    if op == 'plist.set' and isinstance(args.get('key'), list) and (
            not args['key'] or not all(isinstance(k, (str, int)) and not isinstance(k, bool) for k in args['key'])):
        bad.append('plist.set: key is a non-empty list of dictionary keys and array indexes')
    return bad + _arg_reason_problems(e)


def _arg_reason_problems(e):
    """A plist.set of a boot-args string names a reason for each argument: arg_reasons maps every argument of the
    value, exactly as written, to a non-empty reason. Other edits carry no arg_reasons."""
    args = e.get('args') if isinstance(e.get('args'), dict) else {}
    key = args.get('key')
    listed = e.get('op') == 'plist.set' and isinstance(key, list) and key and key[-1] in ARG_LIST_KEYS
    reasons = e.get('arg_reasons')
    if not listed:
        return [] if reasons is None else ['arg_reasons only goes with a plist.set of %s' % ', '.join(sorted(ARG_LIST_KEYS))]
    value = args.get('value')
    if not isinstance(value, str):
        return ['plist.set: %s must be a string' % key[-1]]
    tokens = value.split()
    if not isinstance(reasons, dict):
        return ['arg_reasons is required: {ARGUMENT: REASON} for each argument of %s' % key[-1]]
    bad = []
    if len(set(tokens)) != len(tokens):
        bad.append('%s repeats an argument' % key[-1])
    missing = [t for t in tokens if t not in reasons]
    if missing:
        bad.append('arg_reasons has no reason for %s' % ', '.join(missing))
    extra = sorted(set(reasons) - set(tokens))
    if extra:
        bad.append('arg_reasons names %s, not in %s' % (', '.join(extra), key[-1]))
    empty = sorted(t for t, r in reasons.items() if not (isinstance(r, str) and r.strip()))
    if empty:
        bad.append('arg_reasons: empty reason for %s' % ', '.join(empty))
    return bad


def origin_text(origin):
    text = {'apple': 'Apple', 'tahoe': 'Tahoe donor', 'oclp': 'OCLP', 'hao': 'hao',
            'ventura': 'Apple macOS 13'}.get(origin.get('kind'), '?')
    if origin.get('tree'):
        text = 'every file under it from ' + text
    if origin.get('name'):
        text += ' · ' + origin['name']
    if origin.get('row'):
        text += ' (row %s)' % origin['row']
    return text


def where_text(e):
    if 'at' in e:
        return 'at %#x' % offset(e['at'])
    if 'base' in e:
        return 'near %s (within %d bytes)' % (e['base'], e['limit'])
    return 'in %s' % e['section']


def edit_summary(e):
    """One line: what kind of change and where."""
    kind = e['kind']
    if kind == 'literal':
        n = e.get('count', 1)
        return 'literal %s, %d byte%s%s' % (where_text(e), len(hexbytes(e['find'])),
                                          '' if len(hexbytes(e['find'])) == 1 else 's',
                                          '' if n == 1 else ', %d places' % n)
    if kind == 'matcher':
        n = len(e.get('resolved', {}))
        return 'matcher %s%s' % (e.get('fn', '(resolved sites only)'),
                                 ', resolved for %d input%s' % (n, '' if n == 1 else 's') if n else '')
    op, args = e['op'], e.get('args', {})
    if op == 'macho.add-dylib':
        return '%s %s %s' % (op, 'LC_LOAD_WEAK_DYLIB' if args.get('weak') else 'LC_LOAD_DYLIB', args['path'])
    if op in ('macho.set-install-name', 'macho.weaken-dylib'):
        return '%s %s' % (op, args['path'])
    if op == 'macho.set-info-plist':
        return '%s (%d bytes)' % (op, len(args['xml']))
    if op == 'plist.set':
        return '%s %s = %s' % (op, ':'.join(str(k) for k in args['key']), json.dumps(args['value']))
    if op == 'text.insert':
        first = args['after'].strip().splitlines()[0] if args['after'].strip() else args['after']
        return '%s %d line%s after "%s"%s' % (op, args['text'].count('\n'), '' if args['text'].count('\n') == 1 else 's',
                                             first[:40], ', unless already present' if args.get('unless_present') else '')
    if op in EXTERNAL_ARGS:
        what = ', '.join(args.get('bundles') or args.get('keys') or [args.get('comment', '')])
        if 'enabled' in args:
            what += ' Enabled = %s' % json.dumps(args['enabled'])
        elif 'value' in args or 'value_from' in args:
            what += ' = %s' % (json.dumps(args['value']) if 'value' in args else args['value_from'])
        return '%s %s%s (applied by %s)' % (op, what, ', when ' + args['when'] if args.get('when') else '', args['tool'])
    if op in EXTERNAL_OPS:
        return '%s (applied by %s)' % (op, EXTERNAL_OPS[op])
    return op


def describe(spec):
    """Plain-text explanation of SPEC: the file, where it comes from, and each edit in order with its reason."""
    lines = [spec['path'],
             '  origin   %s' % origin_text(spec['origin']),
             '  applied  by the %s' % spec.get('applied_by', 'installer')]
    if spec.get('when_target'):
        lines.append('  only     on targets whose platform_data has %s' % spec['when_target'])
    for n, e in enumerate(spec['edits'], 1):
        lines.append('  %d. %s  %s' % (n, e['id'], edit_summary(e)))
        if e['kind'] == 'literal':
            lines.append('       bytes  %s  ->  %s' % (spaced(hexbytes(e['find'])), spaced(hexbytes(e['replace']))))
        if e.get('asm'):
            lines.append('       asm    %s  ->  %s' % (e['asm']['before'], e['asm']['after']))
        lines.append('       why    %s' % e['reason'])
        for arg, why in e.get('arg_reasons', {}).items():
            lines.append('         %s  %s' % (arg, why))
        if e.get('evidence'):
            lines.append('       proof  %s' % e['evidence'])
    lines.append('  sign     %s' % sign_text(spec.get('sign')))
    return lines


def sign_text(sign):
    if not sign:
        return 'not signed'
    out = 'ad hoc, once'
    if sign.get('identifier'):
        out += ', identifier %s' % sign['identifier']
    if sign.get('preserve'):
        out += ', keeping the file\'s %s' % ', '.join(sign['preserve'])
    if sign.get('layout') == 'host':
        out += ', in the host\'s tight signature layout'
    src = sign.get('entitlements_from')
    if src:
        out += ', with the entitlements of %s' % (
            "%s's %s" % (origin_text({'kind': src['kind']}), src['path']) if 'path' in src
            else 'row %s%s' % (src.get('row'), ' ' + src['source'] if src.get('source') else ''))
    return out


def codesign_args(sign, existing_identifier=None, entitlements_file=None):
    """codesign arguments for SIGN; EXISTING_IDENTIFIER is the input file's, when SIGN preserves it;
    ENTITLEMENTS_FILE holds the entitlements (an XML plist, as `codesign -d --entitlements - --xml` prints them)
    of the file SIGN's entitlements_from names."""
    if sign.get('entitlements_from') and not entitlements_file:
        raise ValueError('sign takes its entitlements from another file (entitlements_from), and none was given')
    args = ['codesign', '-f', '-s', '-']
    preserve = [p for p in sign.get('preserve', []) if p != 'identifier']
    if sign.get('identifier'):
        args += ['-i', sign['identifier']]
    elif 'identifier' in sign.get('preserve', []):
        if not existing_identifier:
            raise ValueError('sign preserves the identifier, but the input file has none')
        args += ['-i', existing_identifier]
    if preserve:
        args.append('--preserve-metadata=' + ','.join(preserve))
    if sign.get('entitlements_from'):
        args += ['--entitlements', str(entitlements_file)]
    return args
