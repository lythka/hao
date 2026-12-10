"""Generate a source-built witness lookup using the target's native policy state."""
import json
from pathlib import Path
import struct
import subprocess
import uuid

from .exports import require
from .runtime_probes import cached_symbols, disk_symbols, unique_symbol, Disassembler
from .swift_metadata import ROOT, pointer_entries, provenance, write_json
from .third_party import gum_devkit, GUM_VERSION


def policy_profile(read, symbols, dis):
    name,metadata=unique_symbol(symbols,'28getLibPrespecializedMetadataEP')
    _,changed=unique_symbol(symbols,'28libPrespecializedImageLoadedEv')
    _,callback=unique_symbol(symbols,'LazyI22LibPrespecializedStateE19defaultInitCallback')
    initializer=symbols[name+'.cold.1']
    state=symbols['__ZL17LibPrespecialized']
    def instructions(address):
        end=min(value for value in symbols.values() if value>address)
        return dis.interval(read(address,end-address),address)[0]
    notifications=instructions(changed)
    disables=[i for i in notifications if i.data[:2]==b'\xc7\x05' and i.data[-4:]==b'\x04\0\0\0']
    require(len(disables)==1,'unsupported Swift image-override mode update')
    mode=disables[0].rip_target
    body=instructions(metadata)
    checks=[i for i in body if i.data[:3]==b'\x48\x83\x3d' and i.data[-1:]==b'\xff']
    require(len(checks)==1,'unsupported Swift lazy initialization check')
    once=checks[0].rip_target
    require(any(i.rip_target==mode and i.data[:2]==b'\x8b\x05' for i in body),
            'Swift metadata lookup does not read the image-override mode')
    init=instructions(initializer)
    # The target's outlined Lazy::get initializer passes token, storage, and
    # constructor callback to once_f. Reuse it without reconstructing Lazy<T>.
    arguments={i.data[:3]:i.rip_target for i in init if i.data[:2]==b'\x48\x8d'}
    require(arguments=={b'\x48\x8d\x3d':once,b'\x48\x8d\x35':state,b'\x48\x8d\x15':callback},
            'unsupported Swift outlined lazy initializer arguments')
    require(any(i.direct_target==initializer for i in body),'Swift metadata lookup does not call its initializer')
    return dict(once=once,mode=mode,initialize=initializer,state=state,
                metadata_lookup=metadata,override_callback=changed)


# The eight function-type entries (KINDS.md): each gets a redirect; all key on the first one's address.
FUNCTION_ENTRIES = (('function', '_swift_getFunctionTypeMetadata'), ('function0', '_swift_getFunctionTypeMetadata0'),
                    ('function1', '_swift_getFunctionTypeMetadata1'), ('function2', '_swift_getFunctionTypeMetadata2'),
                    ('function3', '_swift_getFunctionTypeMetadata3'),
                    ('function_differentiable', '_swift_getFunctionTypeMetadataDifferentiable'),
                    ('function_global_actor', '_swift_getFunctionTypeMetadataGlobalActor'),
                    ('function_extended', '_swift_getExtendedFunctionTypeMetadata'))


def tuple_entry_prefix(read, symbols, dis):
    """Bytes between a tuple's TupleCacheEntry and its metadata, as swift_checkMetadataState computes it: after
    the tuple-kind compare (769), the one negative constant added to the metadata pointer before the entry's
    awaitSatisfyingState call."""
    name = next(n for n in symbols if n.startswith('__ZL22performOnMetadataCache') and 'swift_checkMetadataState' in n
                and '.cold.' not in n)
    start = symbols[name]
    end = min(value for value in symbols.values() if value > start)
    body = dis.interval(read(start, end - start), start)[0]
    import re
    compare = next(i for i, ins in enumerate(body) if re.search(r'cmpq\s+\$769,', ins.text))
    adds = []
    for ins in body[compare:compare + 16]:
        m = re.search(r'addq\s+\$(-\d+), %r', ins.text)
        if m:
            adds.append(-int(m.group(1)))
        if ins.direct_target is not None and ins.data[0] == 0xe8:
            break
    require(len(adds) == 1, 'unsupported tuple cache entry lookup in swift_checkMetadataState')
    return adds[0]


def profile(family):
    _,roots=pointer_entries(family)  # This backport's policy ABI is the v1.4 runtime.
    symbols=cached_symbols(family,'/usr/lib/swift/libswiftCore.dylib')
    dyld=cached_symbols(family,'/usr/lib/system/libdyld.dylib')
    dis=Disassembler()
    try:
        result=policy_profile(family.read,symbols,dis)
        _,entry=unique_symbol(symbols,'16_getWitnessTableEP')
        return dict(schema=1,kind='swift-witness-runtime',base=roots['base'],
            cache_uuid=str(uuid.UUID(bytes=bytes(family.main.data[88:104]))),
            entry=entry,metatype_entry=symbols['_swift_getMetatypeMetadata'],
            objc_wrapper_entry=symbols['_swift_getObjCClassMetadata'],
            existential_entry=symbols['_swift_getExistentialTypeMetadata'],
            function_entries={name: symbols[symbol] for name, symbol in FUNCTION_ENTRIES},
            never_descriptor=symbols['_$ss5NeverOMn'],error_protocol=symbols['_$ss5ErrorMp'],
            tuple_entry=symbols['_swift_getTupleTypeMetadata'],
            tuple_entry_prefix=tuple_entry_prefix(family.read,symbols,dis),
            lookup=dyld['__dyld_find_pointer_hash_table_entry'],**result)
    finally:dis.close()


def prepare(devkit,output):
    from .artifacts import helper
    relocator = helper('relocate')
    obj = helper('runtime-object')
    if relocator is None or obj is None:
        require(devkit is not None, 'developer runtime production requires a Frida devkit')
        return produce(devkit, output)
    import shutil
    output = output.resolve()
    output.mkdir(parents=True, exist_ok=False)
    shutil.copy2(relocator, output/'relocate')
    shutil.copy2(obj, output/'runtime.o')
    write_json(output/'build.json', provenance([relocator, obj], operation='swift-witness-runtime-toolchain'))
    return output


def produce(devkit,output):
    output=output.resolve();output.mkdir(parents=True,exist_ok=False)
    gum=gum_devkit(devkit,output)
    # The amalgamated devkit already contains these public declarations. The
    # unchanged upstream relocator header references their standalone names.
    for name in ('gumx86writer.h','capstone.h'):
        (gum/name).write_text('#include "frida-gum.h"\n')
    from .third_party import frida_gum, frida_gum_license
    vendor=frida_gum()
    relocate=ROOT/'tools/swift-witness-relocate.c'
    runtime=ROOT/'tools/swift-witness-runtime.c'
    from .compilers import c
    flags=[*c(),'-arch','x86_64','-mmacosx-version-min=14.0','-O2','-Wall','-Wextra','-Werror']
    commands=[flags+['-Wl,-reproducible','-ffile-prefix-map='+str(output)+'=/build','-I',str(gum),'-I',str(vendor),str(relocate),'-L',str(gum),'-lfrida-gum','-lresolv','-o',str(output/'relocate')],
        ['codesign','-s','-',str(output/'relocate')],
        # runtime.o is linked into the macOS 27 shared cache: it targets that release, as the guest
        # provider objects that read its header do.
        [*flags[:flags.index('-mmacosx-version-min=14.0')],'-mmacosx-version-min=27.0',
         *flags[flags.index('-mmacosx-version-min=14.0')+1:],
         '-ffreestanding','-fno-stack-protector','-fno-asynchronous-unwind-tables','-fvisibility=hidden',
         '-I',str(ROOT/'tools'),'-I',str(ROOT.parent/'swift'),'-c',str(runtime),'-o',str(output/'runtime.o')]]
    with (output/'compile.log').open('w') as log:
        for command in commands:subprocess.run(command,stdout=log,stderr=subprocess.STDOUT,check=True)
    write_json(output/'build.json',provenance([devkit,relocate,runtime,ROOT/'tools/swift-witness-runtime.h',
        ROOT/'tools/swift-class-registration.h',
        ROOT.parent/'swift/hao/swmd_provider.h',ROOT.parent/'swift/hao/swmd_provider.c',
        vendor/'gumx86relocator.h',frida_gum_license(),Path(__file__),Path(__file__).with_name('third_party.py')],
        operation='swift-witness-runtime-toolchain',architecture='x86_64',frida_gum=GUM_VERSION,commands=commands))
    return output


def link(toolchain,code_address,data_address,output):
    from .artifacts import helper
    from .witness_template import emit
    template = helper('witness-template')
    if template is not None:
        return emit(template, toolchain / 'runtime.o', code_address, data_address)
    return developer_link(toolchain, code_address, data_address, output)


def developer_link(toolchain,code_address,data_address,output):
    """Let the platform linker resolve all code-to-configuration references."""
    binary=output/'runtime.dylib'
    from .compilers import c
    command=[*c(),'-arch','x86_64','-dynamiclib','-mmacosx-version-min=14.0',
             '-Wl,-no_fixup_chains','-Wl,-no_uuid',f'-Wl,-segaddr,__TEXT,{code_address:#x}',
             f'-Wl,-segaddr,__DATA,{data_address:#x}','-Wl,-install_name,/swift-witness-runtime',
             str(toolchain/'runtime.o'),'-o',str(binary)]
    subprocess.run(command,check=True,capture_output=True)
    raw=binary.read_bytes();position=32;segments={}
    for _ in range(struct.unpack_from('<I',raw,16)[0]):
        kind,size=struct.unpack_from('<II',raw,position)
        if kind==0x19:
            name=raw[position+8:position+24].rstrip(b'\0').decode()
            segments[name]=struct.unpack_from('<4Q',raw,position+24)
        if kind==0x80000022:
            require(not any(struct.unpack_from('<8I',raw,position+8)),
                    'witness runtime unexpectedly needs dynamic binding or rebasing')
        position+=size
    text,text_size,file_offset,file_size=segments['__TEXT']
    data=segments['__DATA'][0]
    symbols,_=disk_symbols(binary)
    require((text,data)==(code_address,data_address),'linker changed witness runtime placement')
    return raw[file_offset:file_offset+file_size].ljust(text_size,b'\0'),symbols,command


# swift-witness-runtime.h HAO_RUNTIME_BASE_BIAS: a slide-info v2 pointer to the cache base itself would be offset 0,
# which dyld reads as null, so the function and tuple runtimes take base + this bias.
RUNTIME_BASE_BIAS = 4096


def class_table(address,count,globals_count=0):
    """Where the class registration table lies in the runtime data page: COUNT record addresses, COUNT state words
    (u32), COUNT owner words, the image info, then (with GLOBALS_COUNT field offset globals to set) COUNT + 1 start
    indices (u32) and the (global address, offset) pairs."""
    states=address+8*count
    owners=(states+4*count+7)&~7
    image_info=owners+8*count
    end=image_info+8
    if not globals_count:
        return dict(classes=address,states=states,owners=owners,image_info=image_info,end=end)
    starts=end
    pairs=(starts+4*(count+1)+7)&~7
    return dict(classes=address,states=states,owners=owners,image_info=image_info,global_starts=starts,global_pairs=pairs,
                end=pairs+16*globals_count)


def pack_table_address(shape_address,metadata_shapes,classes,globals_count):
    """Where the static pack table lies in the runtime data page: after the class table, else after the shapes."""
    after=shape_address+16*len(metadata_shapes or ())
    return class_table(after,len(classes),globals_count)['end'] if classes else after


def class_functions(family):
    """objc_readClassPair, sched_yield, pthread_self, dyld_image_header_containing_address in FAMILY."""
    from .runtime_probes import cached_symbols
    return [cached_symbols(family,'/usr/lib/libobjc.A.dylib')['_objc_readClassPair'],
            cached_symbols(family,'/usr/lib/system/libsystem_pthread.dylib')['_sched_yield'],
            cached_symbols(family,'/usr/lib/system/libsystem_pthread.dylib')['_pthread_self'],
            cached_symbols(family,'/usr/lib/system/libdyld.dylib')['_dyld_image_header_containing_address']]


def recipe(family,toolchain,layout,output,*,metatypes=False,objc_wrappers=False,existentials=False,functions=False,
           tuples=False,metadata_shapes=None,guest_region_size=0,classes=(),class_globals=None,packs=()):
    """CLASSES: the address points of hao-added generic class records; the metadata redirect registers each with
    Objective-C before a hit returns it (swift-class-registration.h, METADATA-CONTRACT 4.3), so it is installed
    whenever there are any, with or without normalized shapes. CLASS_GLOBALS {address: [(global, offset)]}: the field
    offset globals the registration sets for a record (swift_dependency_install.class_registration)."""
    class_globals=class_globals or {}
    require(set(class_globals)<=set(classes),'field offset globals for a record that is not listed')
    globals_count=sum(len(v) for v in class_globals.values())
    output.mkdir(parents=True,exist_ok=False)
    p=profile(family)
    code_address=layout['swift_runtime_code']['address']
    data_address=layout['swift_runtime_data']['address']
    blob,symbols,command=link(toolchain,code_address,data_address,output)
    from .artifacts import helper
    relocator = helper('relocate') or toolchain/'relocate'
    patches,relocations,pointers=[],{},[]
    data_size=0
    families=[('witness',p['entry'],layout['swift_witness_table']['address'])]
    if metatypes:
        families.append(('metatype',p['metatype_entry'],layout['swift_metatype_table']['address']))
    if objc_wrappers:
        # Objective-C class wrappers share the constructor-keyed table with metatypes (KINDS.md).
        families.append(('objc_wrapper',p['objc_wrapper_entry'],layout['swift_metatype_table']['address']))
    if existentials:
        families.append(('existential',p['existential_entry'],layout['swift_metatype_table']['address']))
    if tuples:
        from .swift_kinds import TUPLE_ENTRY_PREFIX
        require(p['tuple_entry_prefix']==TUPLE_ENTRY_PREFIX,
                'this runtime places tuple cache entries differently from the captured records')
        families.append(('tuple',p['tuple_entry'],layout['swift_metatype_table']['address']))
    if functions:
        families += [(name,p['function_entries'][name],layout['swift_metatype_table']['address'])
                     for name,_ in FUNCTION_ENTRIES]
    if metadata_shapes or classes or packs:
        require(not packs or '_hao_metadata_packs' in symbols,
                'pack-keyed records need the witness runtime that looks packs up by their elements: rebuild '
                'runtime-helpers from this source')
        require(not classes or '_hao_class_registration' in symbols,
                'class records need the witness runtime that registers them before a hit returns them: rebuild '
                'runtime-helpers from this source (METADATA-CONTRACT 4.3)')
        families.append(('metadata',p['metadata_lookup'],
                         layout['swift_normalized_table']['address'] if metadata_shapes else 0))
    shape_address=data_address+4096
    scalar_fields=[]
    for name,entry,table in families:
        require('_hao_'+name+'_lookup' in symbols,
                'the witness runtime object has no '+name+' redirect: rebuild runtime-helpers from this source')
        wrapper=symbols['_hao_'+name+'_lookup']
        config=symbols['_hao_'+name+'_runtime']
        blob+=bytes(-len(blob)%16)
        trampoline=code_address+len(blob)
        source=output/(name+'-entry.bin');source.write_bytes(family.read(entry,256))
        def relocate(slide,suffix):
            patch=output/(name+'-entry-patch'+suffix+'.bin');fallback=output/(name+'-fallback'+suffix+'.bin')
            result=subprocess.run([str(relocator),str(source),hex(entry+slide),hex(wrapper+slide),
                hex(trampoline+slide),str(patch),str(fallback)],check=True,capture_output=True,text=True)
            return patch.read_bytes(),fallback.read_bytes(),json.loads(result.stdout)
        patch,fallback,relocation=relocate(0,'')
        shifted_patch,shifted_fallback,_=relocate(0x100000,'-slid')
        require((patch,fallback)==(shifted_patch,shifted_fallback),'relocated '+name+' entry contains absolute addresses')
        blob+=fallback
        fields=[p['once'],p['initialize'],p['mode'],table,p['lookup']]
        if name=='metatype':fields.append(entry)
        fields.append(trampoline)
        if name in dict(FUNCTION_ENTRIES):
            # struct FunctionRuntime: table, lookup, key (the first entry), cache base for scalar key words,
            # the relocated original, and the two descriptors the extended entry's normalization compares.
            fields=[table,p['lookup'],p['function_entries']['function'],p['base']+RUNTIME_BASE_BIAS,trampoline,
                    p['never_descriptor'],p['error_protocol']]
        if name=='tuple':
            fields=[table,p['lookup'],entry,p['base']+RUNTIME_BASE_BIAS,trampoline]
        if name in ('objc_wrapper','existential'):
            # struct ObjCWrapperRuntime: no policy fields. The table is a top-level cache for this kind, so it is
            # consulted in every mode (KINDS.md: a mode change after launch must not change a wrapper's identity).
            fields=[table,p['lookup'],entry,trampoline]
        if name=='metadata':
            # struct MetadataRuntime: mode, table, lookup, original, shapes, count, then the class registration
            # (swift-class-registration.h: classes, count, states, owners, objc_readClassPair, sched_yield,
            # pthread_self, dyld_image_header_containing_address, image info) laid out after the shapes.
            fields=[p['mode'],table,p['lookup'],trampoline,shape_address]
            scalar_fields.append((config-data_address+40,struct.pack('<Q',len(metadata_shapes or ()))))
            if classes:
                table_layout=class_table(shape_address+16*len(metadata_shapes or ()),len(classes),globals_count)
                fields+=[None,table_layout['classes'],None,table_layout['states'],table_layout['owners'],
                         *class_functions(family),table_layout['image_info'],
                         table_layout.get('global_starts'),table_layout.get('global_pairs')]
                scalar_fields.append((config-data_address+56,struct.pack('<Q',len(classes))))
            if packs:
                # struct MetadataRuntime's packs and pack_count follow the class registration (offset 136): the
                # sorted static pack pointers, after the class table (or the shapes)
                fields+=[None]*(17-len(fields))+[pack_table_address(shape_address,metadata_shapes,classes,globals_count)]
                scalar_fields.append((config-data_address+144,struct.pack('<Q',len(packs))))
        require(config>=data_address,'runtime configuration precedes data reservation')
        data_size=max(data_size,config-data_address+len(fields)*8)
        pointers.extend(dict(address=config+8*i,target=target) for i,target in enumerate(fields) if target)
        patches.append(dict(address=entry,before=source.read_bytes()[:len(patch)].hex(),after=patch.hex()))
        relocations[name]=dict(wrapper=wrapper,trampoline=trampoline,relocation=relocation)
    from .guest_region import PROVIDER_SIZE, PROVIDER_VERSION, provider_header
    extension=symbols['_hao_swmd_extension']
    require(data_address<=extension and extension+PROVIDER_SIZE<=data_address+4096,
            'guest provider header leaves runtime data reservation')
    data_size=max(data_size,extension+PROVIDER_SIZE-data_address)
    # Provider header v2: the guest-record region's offset from the cache base, when the family has one.
    region=layout.get('swift_guest_records')
    region_offset=region['address']-p['base'] if region and guest_region_size else 0
    scalar_fields.append((extension-data_address,provider_header(region_offset,guest_region_size if region_offset else 0)))
    if metadata_shapes or classes or packs:
        require(data_size<=4096,'Swift runtime configuration overlaps metadata shapes')
        for i,(descriptor,(types,count)) in enumerate(sorted((metadata_shapes or {}).items())):
            address=shape_address+i*16
            pointers.append(dict(address=address,target=p['base']+descriptor))
            scalar_fields.append((address-data_address+8,struct.pack('<II',types,count)))
        data_size=4096+len(metadata_shapes or ())*16
    if classes:
        # sorted record addresses (relocated), one state and one owner word each (0: not registered in this
        # process; the page is copy on write), then objc_image_info {0, 0}
        ordered=sorted(set(classes))
        require(len(ordered)==len(classes),'a class record is listed twice for registration')
        table_layout=class_table(shape_address+16*len(metadata_shapes or ()),len(ordered),globals_count)
        pointers.extend(dict(address=table_layout['classes']+8*i,target=a) for i,a in enumerate(ordered))
        scalar_fields.append((table_layout['image_info']-data_address,struct.pack('<II',0,0)))
        if globals_count:
            # per record (in table order) its first pair; the pairs: the global (relocated) and the record's offset
            starts,pair=[],0
            for a in ordered:
                starts.append(pair)
                for g,value in class_globals.get(a,()):
                    pointers.append(dict(address=table_layout['global_pairs']+16*pair,target=g))
                    scalar_fields.append((table_layout['global_pairs']+16*pair+8-data_address,struct.pack('<Q',value)))
                    pair+=1
            starts.append(pair)
            scalar_fields.append((table_layout['global_starts']-data_address,struct.pack(f'<{len(starts)}I',*starts)))
        data_size=table_layout['end']-data_address
    if packs:
        at=pack_table_address(shape_address,metadata_shapes,classes,globals_count)
        pointers.extend(dict(address=at+8*i,target=a) for i,a in enumerate(packs))
        data_size=at+8*len(packs)-data_address
    require(len(blob)<=layout['swift_runtime_code']['reserve'] and data_size<=layout['swift_runtime_data']['reserve'],
            'Swift runtime exceeds producer reservation')
    data=bytearray(data_size)
    for offset,value in scalar_fields:data[offset:offset+len(value)]=value
    result=dict(schema=1,profile=p,link_command=command,families=relocations,
        blobs=[dict(reservation='swift_runtime_code',address=code_address,data=blob.hex()),
               dict(reservation='swift_runtime_data',address=data_address,data=data.hex())],
        new_pointer_fields=pointers,byte_edits=patches,pointer_edits=[])
    result['class_registration']=dict(records=len(classes),globals=globals_count,
                                      **(dict(class_table(shape_address+16*len(metadata_shapes or ()),len(classes),
                                                          globals_count),
                                              config=symbols['_hao_metadata_runtime'],
                                              entry=p['metadata_lookup']) if classes else {}))
    result['guest_provider']=dict(version=PROVIDER_VERSION,address=extension,offset=extension-p['base'],size=PROVIDER_SIZE,
                                  region_offset=region_offset,region_size=guest_region_size if region_offset else 0)
    # make runtime-probes --runtime-recipe reads this to probe the redirected lookups (cache-use measurement).
    write_json(output/'recipe.json',result)
    return result
