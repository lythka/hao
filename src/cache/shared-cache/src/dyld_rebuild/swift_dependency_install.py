"""Prepare Swift payloads and register each ABI family's distinct lookup map."""
import struct
from .exports import Refusal, require
from .image_indexes import swift_roots
from .swift_graph import materialize_dependencies
from .swift_kinds import constructor_keyed, kind_of
from .swift_metadata import emit_table
from .witness_runtime import recipe as runtime_recipe


def class_registration(result,family,allocation):
    """The address points of the hao-added generic class records the runtime must register before a hit returns
    them (swift-class-registration.h), after checking the table is complete and every superclass is ready.

    A class row whose address lies in this build's metadata allocation is hao's, whether it was emitted for its own
    key or is an alias (`existing`, `canonical_alias`) of one emitted for another key: listed once. A class row
    outside it must be one of Apple's prespecialized entries (its key in the source table, not an alias): exempt,
    Swift's behaviour unchanged. A listed record's superclass must be another listed record (registered first), or
    image-backed: a static class or an Apple entry (the runtime checks the image is loaded). Refused until accepted."""
    rows=[r for r in result['records'] if r.get('abi_family')=='generic-class']
    if not rows:
        return []
    from .swift_class import NATIVE_CLASS_RECORDS_ACCEPTED
    require(NATIVE_CLASS_RECORDS_ACCEPTED,
            f'the catalog holds {len(rows)} hao-added generic class records; they are not shipped until review '
            'accepts their registration before return (the metadata contract, section 4.3)')
    end=allocation+len(result['data'])
    base=result['roots']['base']
    original={tuple(k) for k in result['original']}
    listed=set()
    for r in rows:
        if allocation<=r['address']<end:
            listed.add(r['address'])
        else:
            require(r.get('existing') and not r.get('canonical_alias') and tuple(r['key']) in original,
                    f'class record {r["id"]} lies outside the allocation but is not an Apple entry')
    from .swift_metadata import References
    refs=References(family)
    targets={p['address']:p['target'] for p in result['pointers']}
    apple={base+v for values in result['original'].values() for v in values}
    for address in sorted(listed):
        superclass=targets.get(address+8)
        require(superclass is not None,f'class record at {address:#x} has no superclass relocation')
        if superclass in listed or superclass in apple:
            continue
        try:
            refs.encode(superclass)
        except Refusal:
            require(False,f'class record at {address:#x}: superclass {superclass:#x} is neither a listed record nor '
                    'image-backed')
    return sorted(listed)


def prepare(catalog,family,layout,output,toolchain,guest_catalogs=()):
    result=materialize_dependencies(catalog,family,layout['swift_metadata']['address'])
    classes=class_registration(result,family,layout['swift_metadata']['address'])
    roots=result['roots'];base=roots['base']
    metadata,metadata_lookup=emit_table(result['metadata_entries'],output/'metadata')
    _,tables=swift_roots(family)
    slot=len(tables['pointer_tables'])
    kinds=['witness'] + (['metatype'] if result['metatype_entries'] else [])
    if result['normalized_entries']:kinds.append('normalized')
    require(slot+len(kinds)<=8,'dyld has no free pointer-table registration slots')
    blobs=[dict(reservation=name,address=layout[name]['address'],data=data.hex()) for name,data in (
        ('swift_metadata',result['data']),('swift_table',metadata)) if data]
    reports,edits={},[]
    for index,kind in enumerate(kinds,slot):
        table,lookup=emit_table(result[kind+'_entries'],output/kind)
        reservation='swift_'+kind+'_table'
        address=layout[reservation]['address']
        registration=base+struct.unpack_from('<Q',family.main.data,376)[0]+40+index*8
        require(family.read(registration,8)==bytes(8),'dyld '+kind+' registration slot is occupied')
        blobs.append(dict(reservation=reservation,address=address,data=table.hex()))
        reports[kind]=dict(lookup=lookup,registration=registration)
        edits.append(dict(address=registration,before=bytes(8).hex(),after=struct.pack('<Q',address-base).hex()))
    # The constructor-keyed table (registered as 'metatype') holds every constructor-keyed kind; each kind present
    # gets the redirect at its own constructor.
    present={kind_of(r) for r in result['records']}
    # The guest-record region (contract 3a): each guest catalog resolved for this family (image references against
    # it, native catalog records at the addresses just given them); empty when there are none.
    region=b'';guest_reports=[]
    if 'swift_guest_records' in layout:
        import json as _json
        from pathlib import Path as _Path
        from .guest_records import entry as guest_entry
        from .guest_region import build_region, read_region
        from .swift_metadata import References
        refs=References(family)
        installed={r['id']:r['address'] for r in result['records']}
        # native class records are never named by a guest record (guest_records.entry, the metadata contract 4.3)
        native_classes=frozenset(r['id'] for r in result['records'] if r.get('abi_family')=='generic-class')
        entries,images=[],set()
        for path in guest_catalogs:
            blob,used,report=guest_entry(_json.loads(_Path(path).read_text()),refs.decode,refs.base,installed,
                                         native_classes=native_classes)
            guest_reports.append(dict(report,catalog=str(path)))
            if blob:entries.append(blob);images.update(used)
        region=build_region(entries,sorted(images))
        read_region(region)
        require(len(region)<=layout['swift_guest_records']['reserve'],'guest-record region exceeds its reservation')
        blobs.append(dict(reservation='swift_guest_records',address=layout['swift_guest_records']['address'],data=region.hex()))
    runtime=runtime_recipe(family,toolchain,layout,output/'runtime',metatypes='metatype' in present,classes=classes,
                           objc_wrappers='objc-class-wrapper' in present,existentials='existential' in present,
                           functions='function' in present,tuples='tuple' in present,
                           metadata_shapes=result['metadata_shapes'],guest_region_size=len(region))
    for row in blobs:
        require(len(bytes.fromhex(row['data']))<=layout[row['reservation']]['reserve'],'Swift dependency allocation too small')
    metadata_address=layout['swift_table']['address']
    records=[r for r in result['records'] if r['kind']=='metadata' and not constructor_keyed(r)]
    witnesses=[r for r in result['records'] if r['kind']=='protocol-witness']
    report=dict(schema=1,blobs=blobs+runtime['blobs'],records=records,witnesses=witnesses,guest_records=guest_reports,
        new_pointer_fields=result['pointers']+runtime['new_pointer_fields'],
        retained_entries=[dict(key=list(k),values=v) for k,v in sorted(result['original'].items())],
        original_keys=len(result['original']),total_keys=len(result['metadata_entries']),source_lookup=metadata_lookup,
        witness_lookup=reports['witness']['lookup'],witness_registration=reports['witness']['registration'],witness_runtime=runtime,
        pointer_edits=[dict(address=roots['swift_pointer'],expected=roots['table'],target=metadata_address,
                            member_before=True,member_after=True)],
        byte_edits=[dict(address=roots['dyld_offset'],before=struct.pack('<Q',roots['table']-base).hex(),
                         after=struct.pack('<Q',metadata_address-base).hex())]+edits+runtime['byte_edits'])
    if 'metatype' in reports:
        # 'metatypes' lists every row of the constructor-keyed table, so the final readback counts it whole.
        report.update(metatypes=[r for r in result['records'] if constructor_keyed(r)],
                      metatype_registration=reports['metatype']['registration'],metatype_lookup=reports['metatype']['lookup'])
        wrappers=[r for r in result['records'] if kind_of(r)=='objc-class-wrapper']
        if wrappers:report['objc_class_wrappers']=wrappers
        existentials=[r for r in result['records'] if kind_of(r)=='existential']
        if existentials:report['existentials']=existentials
        functions=[r for r in result['records'] if kind_of(r)=='function']
        if functions:report['functions']=functions
        tuples=[r for r in result['records'] if kind_of(r)=='tuple']
        if tuples:report['tuples']=tuples
    if 'normalized' in reports:
        report.update(normalized=[dict(key=list(k),address=base+v[0]) for k,v in sorted(result['normalized_entries'].items())],
                      normalized_registration=reports['normalized']['registration'],normalized_lookup=reports['normalized']['lookup'])
    return report
