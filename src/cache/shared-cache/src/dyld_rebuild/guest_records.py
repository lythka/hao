"""Guest metadata records resolved for the family being built: one region entry per app (guest_region.py).

Input: a guest catalog (kind hao-guest-metadata-catalog, schema 2) that names its app (`app`: guest UUID, cdhash, hash
type) and refers to what it depends on only by portable identity: image references (image, UUID, segment, section,
offset), records of its own (owned), its own data (local), scalars, the guest image, callback bridges, and objects the
native catalog installed (catalog_record: that row's identity). This module resolves image references against the
family and catalog_record against the addresses the build gave the native catalog's rows, then encodes the records
the runtime admits as one graph v2 entry (v3 when it holds a parameter pack) bound to its app only (generator, cache and Swift UUIDs zero, provider
offset 0). A record that depends on anything unresolvable, or that has no key depending on the app, is left out
together with everything that depends on it; the report counts them, says why per record and names each missing
dependency by portable identity (left_out_report). No address from another cache is ever used.
"""
import struct
import uuid
from collections import Counter
from functools import lru_cache

from .exports import require
from .guest_region import fnv1a64, GRAPH_HEADER, GRAPH_MAGIC, RECORD_VERSION, RECORD_VERSION_PACKS

# A generic class instantiation is a generic record: Swift's generic cache publishes it (swift_class.py builds it).
FAMILY = {'generic-value': 1, 'generic-class': 1, 'protocol-witness': 2, 'metatype': 3, 'tuple': 3, 'existential': 3,
          'function': 3, 'objc-class-wrapper': 3, 'metadata-pack': 4, 'witness-pack': 4}
# Parameter packs (hao-runtime docs/swift-metadata.md, "Parameter packs"): answer no lookup, so they need no key depending on the app; an entry holding
# one is graph version 3.
PACKS = {'metadata-pack', 'witness-pack'}


def names_pack(ref, records):
    return 'owned' in ref and ref['owned'] in records and records[ref['owned']]['record_kind'] in PACKS


def pack_outside_generic(row, records, witness_packs=False):
    """Does a record that is neither generic metadata nor a pack name a parameter pack (an owned pack record or a pack
    count in its key or pointers)? The runtime admits pack arguments only in a generic record's key, laid out by its
    signature (hao-runtime swmd_pack.c hao_swmd_pack_free): any other record naming one makes the whole entry invalid.
    WITNESS_PACKS: the family's runtime also admits a witness table holding witness-table packs in the private slots
    before its address point (entry feature FEATURE_WITNESS_PACKS); the runtime checks each slot against the
    conformance descriptor."""
    if FAMILY.get(row['record_kind']) in (1, 4):
        return False
    if witness_packs and row['record_kind'] == 'protocol-witness':
        return (any('count' in r or names_pack(r, records) for r in row['key'])
                or any('count' in p['ref'] or names_pack(p['ref'], records) and
                       (records[p['ref']['owned']]['record_kind'] != 'witness-pack' or p['offset'] >= row['metadata_offset'])
                       for p in row['pointers']))
    refs = row['key'] + [p['ref'] for p in row['pointers']]
    return any('count' in r or names_pack(r, records) for r in refs)
# include/hao/swmd_graph.h reference kinds
GUEST, OWNED, LOCAL, CACHE, BRIDGE32, BRIDGE64, SCALAR, COUNT = 2, 3, 4, 5, 6, 7, 8, 9
# include/hao/swmd_graph.h entry features (the header word after the relocation count; 0 before features existed),
# in graph version 2 and 3 alike. A runtime refuses an entry with a feature bit it does not know, so a feature is set
# only when the entry uses it and only when the caller says the family's runtime implements it (METADATA-CONTRACT 3a.1).
FEATURE_CLASSES = 1
FEATURE_WITNESS_PACKS = 2
# The region report's version: 2 adds why each record is left out and what it is missing (left_out_report); the
# counts (records, selected, left_out, classes, bytes, native_images) are the same in both.
REPORT_VERSION = 2
# Why a record is left out (left_out_report). The first group are root causes: the record itself cannot be carried, or
# it names an object this family does not have; `dependent` records are left out only because a record they own is.
REASONS = {
    'native-only': 'nothing in it depends on the app: the native catalog\'s to prebuild, not the region\'s',
    'unsupported kind': 'a record kind the region does not carry',
    'packs off': 'a parameter-pack record, and the region is made without --pack-records',
    'classes off': 'a generic class record, and the region is made without --class-records',
    'native key': 'its key does not depend on the app, but its contents do (no lookup could find it)',
    'owned with addend': 'an owned reference with an addend (no graph form)',
    'owned record missing': 'an owned reference to a record the catalog does not have',
    'another app': 'a reference into another app (or a bridge that is not this app\'s)',
    'unnamed cache object': 'a reference to an object of the capture\'s cache that no native catalog row names',
    'catalog record not installed': 'a native catalog record this family does not install',
    'pack not named': 'a parameter pack no carried record names',
    'pack outside generic metadata': 'a witness table or other non-generic record keyed by or pointing to a '
                                     'parameter pack (the runtime admits packs in generic metadata keys and, with '
                                     '--witness-pack-records, in a witness table\'s conditional slots)',
    'dependent': 'it owns a record that is left out',
}


def portable(ref):
    """A reference as the report names it: the catalog's own portable form, an owned record by its id."""
    if 'owned' in ref:
        return {'record': ref['owned'], **({'addend': ref['addend']} if ref.get('addend') else {})}
    if 'image' in ref:
        return {k: ref[k] for k in ('image', 'image_uuid', 'segment', 'section', 'offset')}
    return dict(ref)


def left_out_report(records, selected, own_guest, guest_key, installed, packs, classes, native_classes=frozenset(),
                    witness_packs=False):
    """Why each left-out record is left out, and the missing dependencies behind it (report version 2).

    Returns dict(left_out_by_reason, missing, missing_by_reason, left_out_records). A missing dependency is a root
    cause, named by portable identity: a native-only record (the record: kind, name, key, and its id in this catalog,
    which the native step turns into a constructor of the stock cache), a record the region cannot carry (its kind,
    name and reason), an unnamed object of the capture's cache (cache UUID and offset, and the records naming it) or
    a native catalog record this family does not install (its identity) or a native generic class record, which a
    guest record may not name (reason `native class`, METADATA-CONTRACT 4.3). Each lists how many left-out records it
    blocks (`blocks`; `blocks_app` those whose key depends on the app) and for how many it is the only cause
    (`only`, `only_app`). Native-only records that block nothing are only counted (left_out_by_reason).
    left_out_records: [record id, reason, [indices into missing]] per other left-out record."""
    kept = {r['id'] for r in selected}

    def refs(row):
        return [(f'key {i}', r) for i, r in enumerate(row['key'])] + \
               [(f'pointer {p["offset"]:#x}', p['ref']) for p in row['pointers']]

    native_memo = {}

    def native(rid, stack=()):
        """Nothing the record reaches through owned references refers to an app (a cycle counts as the app's)."""
        if rid in native_memo:
            return native_memo[rid]
        if rid in stack or rid not in records:
            return False
        ok = True
        for _, ref in refs(records[rid]):
            if 'guest' in ref or 'bridge' in ref or ('owned' in ref and not native(ref['owned'], stack + (rid,))):
                ok = False
                break
        native_memo[rid] = ok
        return ok

    missing, index = [], {}

    def item(key, identity):
        if key not in index:
            index[key] = len(missing)
            missing.append(dict(identity, blocks=0, blocks_app=0, only=0, only_app=0))
        return index[key]

    def record_identity(row, reason):
        return dict(reason=reason, record=row['id'], record_kind=row['record_kind'], name=row.get('name'),
                    key=[portable(r) for r in row['key']])

    def own_reason(rid):
        """(reason, [missing indices]) of the record's own problems, or (None, [])."""
        row = records[rid]
        kind = row['record_kind']
        if native(rid):
            return 'native-only', [item(('record', rid), record_identity(row, 'native-only'))]
        def foreign(ref):
            return ('guest' in ref and not own_guest(ref)) or ('bridge' in ref and not (
                own_guest(ref['bridge']) and own_guest(ref['target']) and ref['width'] in (4, 8)))
        root = None
        if any(foreign(ref) for _, ref in refs(row)):
            root = 'another app'
        elif kind not in FAMILY:
            root = 'unsupported kind'
        elif kind in PACKS and not packs:
            root = 'packs off'
        elif kind == 'generic-class' and not classes:
            root = 'classes off'
        elif kind not in PACKS and not guest_key(rid):
            root = 'native key'
        elif pack_outside_generic(row, records, witness_packs):
            root = 'pack outside generic metadata'
        if root:
            return root, [item(('record', rid), record_identity(row, root))]
        reasons, found = [], []
        for where, ref in refs(row):
            if 'owned' in ref:
                if ref.get('addend'):
                    reasons.append('owned with addend')
                    found.append(item(('record', rid), record_identity(row, 'owned with addend')))
                elif ref['owned'] not in records:
                    reasons.append('owned record missing')
                    found.append(item(('owned', ref['owned']), dict(reason='owned record missing', record=ref['owned'])))
            elif 'cache_object' in ref:
                reasons.append('unnamed cache object')
                i = item(('cache', ref['cache_uuid'], ref['cache_object']),
                         dict(reason='unnamed cache object', cache_uuid=ref['cache_uuid'], cache_object=ref['cache_object'],
                              named_by=[]))
                if len(missing[i]['named_by']) < 8:
                    missing[i]['named_by'].append(dict(record=rid, name=row.get('name'), where=where))
                found.append(i)
            elif 'catalog_record' in ref:
                if ref['catalog_record'] in native_classes:
                    reasons.append('native class')
                    found.append(item(('catalog', ref['catalog_record']),
                                      dict(reason='native class', catalog_record=ref['catalog_record'])))
                elif ref['catalog_record'] not in installed:
                    reasons.append('catalog record not installed')
                    found.append(item(('catalog', ref['catalog_record']),
                                      dict(reason='catalog record not installed', catalog_record=ref['catalog_record'])))
        return (reasons[0] if reasons else None), sorted(set(found))

    blockers = {}

    def blocked(rid, stack=()):
        """(reason, frozenset of missing indices) of a left-out record."""
        if rid in blockers:
            return blockers[rid]
        if rid in stack:
            return 'dependent', frozenset()
        reason, found = own_reason(rid)
        causes = set(found)
        if reason != 'native-only':          # a native record is requested with its whole closure
            for _, ref in refs(records[rid]):
                if 'owned' in ref and ref['owned'] in records and ref['owned'] not in kept:
                    causes |= blocked(ref['owned'], stack + (rid,))[1]
        if reason is None:
            reason = 'dependent' if causes else 'pack not named'
        blockers[rid] = (reason, frozenset(causes))
        return blockers[rid]

    rows, by_reason = [], Counter()
    for rid in records:
        if rid in kept:
            continue
        reason, causes = blocked(rid)
        by_reason[reason] += 1
        rows.append([rid, reason, sorted(causes)])
        app = records[rid]['record_kind'] not in PACKS and guest_key(rid)
        for i in causes:
            if missing[i].get('record') == rid:
                continue
            missing[i]['blocks'] += 1
            missing[i]['blocks_app'] += app
            if len(causes) == 1:
                missing[i]['only'] += 1
                missing[i]['only_app'] += app
    # A native-only record that blocks nothing is simply not the region's (counted in left_out_by_reason): only the
    # roots that keep something out, or that are the app's own records, are listed.
    listed = [i for i, m in enumerate(missing) if m['reason'] != 'native-only' or m['blocks']]
    renumber = {old: new for new, old in enumerate(listed)}
    rows = [[rid, reason, [renumber[i] for i in causes]] for rid, reason, causes in rows if reason != 'native-only']
    missing = [missing[i] for i in listed]
    return dict(left_out_by_reason=dict(by_reason), missing=missing,
                missing_by_reason=dict(Counter(m['reason'] for m in missing)), left_out_records=rows)


def app_identity(catalog):
    """(guest UUID bytes, cdhash bytes, hash type) the catalog is for."""
    app = catalog.get('app') or {}
    guest = uuid.UUID(app['guest']).bytes if app.get('guest') else b''
    cdhash = bytes.fromhex(app.get('cdhash', ''))
    require(len(guest) == 16 and len(cdhash) == 20 and app.get('hash_type'), 'guest catalog names no app identity')
    return guest, cdhash, app['hash_type']


def entry(catalog, decode, base, installed, packs=False, classes=False, native_classes=frozenset(), witness_packs=False):
    """(entry bytes or None, native image UUIDs it references, report). DECODE(ref) is an image reference's address in
    the family, BASE the cache's base address, INSTALLED {native catalog record identity: address in this family}.
    PACKS: carry parameter-pack records (a version 3 entry); without it they are left out with what names them.
    CLASSES: the family's runtime admits generic class records (entry feature FEATURE_CLASSES); without it they are
    left out, with everything naming them, and the app's other records keep a feature-free entry.
    WITNESS_PACKS (with PACKS): its runtime admits witness tables over packs (FEATURE_WITNESS_PACKS, pack_outside_generic).
    NATIVE_CLASSES: identities of the native catalog's generic class records. A guest record naming one (a
    catalog_record reference in its key or pointers) would embed a class the cache runtime registers only when its
    own lookup returns it (swift-class-registration.h): it is left out, with everything depending on it (the metadata
    contract, section 4.3); the report counts them (`native_class`)."""
    require(catalog.get('kind') == 'hao-guest-metadata-catalog' and catalog.get('schema') == 2,
            'not a schema 2 guest metadata catalog')
    guest, cdhash, hash_type = app_identity(catalog)
    app = dict(guest=str(uuid.UUID(bytes=guest)), cdhash=cdhash.hex(), hash_type=hash_type)
    records = {r['id']: r for r in catalog['records']}

    def own_guest(ref):
        return 'guest' in ref and (ref['guest'], ref['cdhash'], ref['hash_type']) == (app['guest'], app['cdhash'], hash_type)

    @lru_cache(None)
    def guest_key(key):
        return any(own_guest(r) or ('owned' in r and guest_key(r['owned'])) for r in records[key]['key'])

    def external(ref):
        if 'catalog_record' in ref:
            return ref['catalog_record'] in installed and ref['catalog_record'] not in native_classes
        if 'cache_object' in ref:
            return False                                   # a source-cache offset: never portable
        if 'guest' in ref:
            return own_guest(ref)
        if 'bridge' in ref:
            return own_guest(ref['bridge']) and own_guest(ref['target']) and ref['width'] in (4, 8)
        if 'image' in ref:
            return True
        return 'local' in ref or 'scalar' in ref or 'count' in ref

    @lru_cache(None)
    def supported(key):
        if key not in records:
            return False
        row = records[key]
        if row['record_kind'] not in FAMILY or (row['record_kind'] in PACKS and not packs):
            return False
        if row['record_kind'] not in PACKS and not guest_key(key):
            return False
        if row['record_kind'] == 'generic-class' and not classes:
            return False
        if pack_outside_generic(row, records, witness_packs):
            return False
        # An owned reference with an addend (a class record's metaclass chained into its superclass record) has no
        # graph form: the runtime's object references name an object's address point only.
        return all((r['owned'] in records and not r.get('addend') and supported(r['owned'])) if 'owned' in r
                   else external(r) for r in row['key'] + [p['ref'] for p in row['pointers']])

    selected = [r for key, r in records.items() if supported(key)]
    # A pack is carried only for a record that names it: on its own it answers nothing.
    named = {ref['owned'] for r in selected if r['record_kind'] not in PACKS
             for ref in r['key'] + [p['ref'] for p in r['pointers']] if 'owned' in ref}
    selected = [r for r in selected if r['record_kind'] not in PACKS or r['id'] in named]
    class_rows = sum(r['record_kind'] == 'generic-class' for r in selected)
    naming = sum(any(r.get('catalog_record') in native_classes for r in row['key'] + [p['ref'] for p in row['pointers']])
                 for row in records.values())
    report = dict(records=len(records), selected=len(selected), left_out=len(records) - len(selected), classes=class_rows,
                  native_class=naming, report_version=REPORT_VERSION)
    report.update(left_out_report(records, selected, own_guest, guest_key, installed, packs, classes, native_classes,
                                  witness_packs))
    if not selected:
        return None, [], report
    indices = {r['id']: i for i, r in enumerate(selected)}
    images = set()

    def reference(ref):
        if 'owned' in ref:
            return (OWNED, indices[ref['owned']], 0, 0)
        if 'local' in ref:
            return (LOCAL, 0, ref['local'], 0)
        if 'scalar' in ref:
            return (SCALAR, 0, ref['scalar'], 0)
        if 'count' in ref:
            return (COUNT, 0, ref['count'], 0)
        if 'catalog_record' in ref:
            return (CACHE, 0, installed[ref['catalog_record']] - base, 0)
        if 'bridge' in ref:
            return (BRIDGE32 if ref['width'] == 4 else BRIDGE64, 0, ref['bridge']['offset'], ref['target']['offset'])
        if 'guest' in ref:
            return (GUEST, 0, ref['offset'], 0)
        images.add(uuid.UUID(ref['image_uuid']).bytes)
        return (CACHE, 0, decode(ref) - base, int(ref.get('executable', False)))

    keys, relocations, objects, data = [], [], [], bytearray()
    for row in selected:
        start_key = len(keys)
        keys.extend(reference(r) for r in row['key'])
        start_relocation = len(relocations)
        relocations.extend((p['offset'], reference(p['ref'])) for p in sorted(row['pointers'], key=lambda p: p['offset']))
        blob = bytes.fromhex(row['data'])
        objects.append((FAMILY[row['record_kind']], start_key, len(row['key']), row.get('type_arguments', len(row['key']) - 1),
                        start_relocation, len(row['pointers']), len(data), len(blob), row['metadata_offset']))
        data.extend(blob)
    object_bytes = b''.join(struct.pack('<6I3Q', *o) for o in objects)
    key_bytes = b''.join(struct.pack('<IIQQ', *r) for r in keys)
    relocation_bytes = b''.join(struct.pack('<QIIQQ', offset, *r) for offset, r in relocations)
    objects_offset = GRAPH_HEADER
    keys_offset = objects_offset + len(object_bytes)
    relocations_offset = keys_offset + len(key_bytes)
    data_offset = relocations_offset + len(relocation_bytes)
    payload = object_bytes + key_bytes + relocation_bytes + bytes(data)
    version = RECORD_VERSION_PACKS if any(r['record_kind'] in PACKS for r in selected) else RECORD_VERSION
    header = struct.pack('<8sII', GRAPH_MAGIC, version, GRAPH_HEADER)
    header += guest + bytes(48)                           # generator, cache, Swift: bound by the family
    header += struct.pack('<20sIIIQQ', cdhash, hash_type, len(objects), 0, GRAPH_HEADER + len(payload), 0)
    features = FEATURE_CLASSES if class_rows else 0
    if any(r['record_kind'] == 'protocol-witness' and any(names_pack(p['ref'], records) for p in r['pointers']) for r in selected):
        features |= FEATURE_WITNESS_PACKS
    header += struct.pack('<4I6Q', 0, len(keys), len(relocations), features, 0,
                          GRAPH_HEADER, objects_offset, keys_offset, relocations_offset, data_offset)
    require(len(header) == GRAPH_HEADER, 'graph header layout')
    blob = bytearray(header + payload)
    struct.pack_into('<Q', blob, 120, fnv1a64(blob))
    report.update(bytes=len(blob), native_images=len(images))
    return bytes(blob), sorted(images), report


def bind_installed_dependencies(catalog, installed_by_key, installed=None, native_classes=frozenset()):
    """CATALOG with each reference to one of its native-only rows (nothing in the row depends on the app) that the
    family installs rewritten as a catalog_record reference to that installed object, and {identity: address} for
    them. INSTALLED_BY_KEY(rows) gives {row id: address} for the rows the family's tables hold under the rows' own
    keys (swift_graph.installed_identities): a guest capture and the native catalog name the same constructor with
    different record ids, so a native row is found by its key, never its id. Class rows are not bound (the metadata
    contract, section 4.3: a native class record is reached only through its own lookup). INSTALLED: {native catalog
    id: address} of the family's native catalog rows; a key reference to one of them (catalog_record, not a class)
    is resolved to that object, so a row built over an object the capture already found in the cache binds too."""
    records = {r['id']: r for r in catalog['records']}
    installed = {i: a for i, a in (installed or {}).items() if i not in native_classes}
    seed = lambda i: 'native-catalog#' + i
    memo = {}

    def native(rid, stack=()):
        if rid not in memo:
            ok = rid in records and rid not in stack
            for ref in (records[rid]['key'] + [p['ref'] for p in records[rid]['pointers']]) if ok else ():
                if 'guest' in ref or 'bridge' in ref or ('owned' in ref and not native(ref['owned'], stack + (rid,))):
                    ok = False
                    break
            memo[rid] = ok
        return memo[rid]

    def key_ref(ref):
        return dict(owned=seed(ref['catalog_record'])) if ref.get('catalog_record') in installed else ref
    rows = [dict(r, name=r.get('name') or rid, key=[key_ref(k) for k in r['key']]) for rid, r in records.items()
            if native(rid) and r['record_kind'] != 'generic-class'
            and all('image' in k or 'scalar' in k or 'count' in k or 'owned' in k or k.get('catalog_record') in installed
                    for k in r['key'])]
    found = installed_by_key(rows, {seed(i): a for i, a in installed.items()})
    if not found:
        return catalog, {}
    name = lambda rid: 'guest-native#' + rid
    def rebind(ref):
        return dict(catalog_record=name(ref['owned'])) if 'owned' in ref and ref['owned'] in found else ref
    out = dict(catalog, records=[dict(r, key=[rebind(k) for k in r['key']],
                                      pointers=[dict(p, ref=rebind(p['ref'])) for p in r['pointers']])
                                 for r in catalog['records']])
    return out, {name(rid): address for rid, address in found.items()}


def build_region_file(cache, native_catalog, guest_catalogs, packs=False, classes=False, witness_packs=False):
    """(region file bytes, per-catalog reports) for the installed cache family CACHE (its main file): each guest
    catalog resolved against that family; native catalog records found by identity where that family installed them
    (NATIVE_CATALOG: the catalog the family was built from), and the guest catalog's own native-only rows by their keys
    (bind_installed_dependencies). PACKS, CLASSES and WITNESS_PACKS as in entry()."""
    import json
    from pathlib import Path
    from .guest_region import build_region, region_file
    from .loader_generation import LoaderFamily
    from .swift_graph import installed_identities
    from .swift_metadata import References
    from .swift_catalog_binary import load_any
    native = load_any(native_catalog)
    family = LoaderFamily(Path(cache))
    try:
        refs = References(family)
        installed = installed_identities(native['records'] + native.get('witnesses', []), family, refs, by_id=True)
        native_classes = frozenset(r['id'] for r in native['records'] if r.get('record_kind') == 'generic-class')
        entries, images, reports = [], set(), []
        for path in guest_catalogs:
            catalog, bound = bind_installed_dependencies(
                json.loads(Path(path).read_text()),
                lambda rows, known: installed_identities(rows, family, refs, by_id=True, known=known),
                installed, native_classes)
            blob, used, report = entry(catalog, refs.decode, refs.base, {**installed, **bound}, packs, classes,
                                       native_classes, witness_packs)
            report['bound_native'] = len(bound)
            reports.append(dict(report, catalog=str(path)))
            if blob:
                entries.append(blob)
                images.update(used)
        cache_uuid = bytes(family.main.data[88:104])
    finally:
        family.close()
    return region_file(cache_uuid, build_region(entries, sorted(images))), reports
