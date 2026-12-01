// Generic class instantiations for swift-graph.c, built only with -DSWIFT_CLASS_GRAPH (CLASSES.md).
// ABI: swiftlang/swift include/swift/ABI/Metadata.h (TargetClassMetadata, TargetClassDescriptor,
// TargetGenericClassMetadataPattern). The node carries the whole allocation Swift made (prefix, header,
// members, the pattern's extra data: metaclass object and RO data), the ivar list Swift cloned for it,
// and the Swift ancestors' descriptors. The host reads every word's role from those descriptors and
// resets what Objective-C wrote after Swift completed the class (caches, realized data words, names).
#ifndef SWIFT_CLASS_GRAPH_H
#define SWIFT_CLASS_GRAPH_H

// Header word indexes from the address point (x86_64, Objective-C interop).
enum { CLASS_ISA, CLASS_SUPER, CLASS_CACHE, CLASS_MASK, CLASS_DATA, CLASS_FLAGS, CLASS_SIZE, CLASS_BOUNDS,
       CLASS_DESCRIPTION, CLASS_IVAR_DESTROYER, CLASS_HEADER };

static const uint16_t *class_generic_header(const uint32_t *d) {
    // Type context (20 bytes), SuperclassType, bounds, immediate members, fields, field offset vector:
    // the generic context header follows at +44; its counts start after the two relative pointers.
    return (const void*)((const char*)d+52);
}

// TargetClassDescriptor trailing objects after the generic requirements, in ABI order: vtable header and
// method descriptors, override table, then (HasCanonicalMetadataPrespecializations) the count and the
// canonical metadata list. Resilient superclasses and singleton/foreign initialization are refused first.
static const int32_t *class_canonical_list(const uint32_t *d, uint32_t *count) {
    uint32_t kind_flags=d[0]>>16;
    *count=0;
    if(!(kind_flags&(1u<<3))) return NULL;
    const uint16_t *g=class_generic_header(d);
    const char *c=(const char*)d+60+((g[0]+3)&~3u)+12*(size_t)g[1];
    if(kind_flags&(1u<<15)) c+=8+8*(size_t)((const uint32_t*)c)[1];
    if(kind_flags&(1u<<14)) c+=4+12*(size_t)((const uint32_t*)c)[0];
    *count=*(const uint32_t*)c;
    return (const int32_t*)(c+4);
}

static int class_swift_metadata(const uintptr_t *c) {
    // SWIFT_CLASS_IS_SWIFT_MASK stays set in the data word after Objective-C realizes the class.
    return c && (c[CLASS_DATA]&2) && c[CLASS_DESCRIPTION];
}

static const char *prepare_argument(const uintptr_t *m, unsigned depth);
// An exact-key argument that is generic class metadata (installed or Apple's): prepare its key the way
// ordinary name resolution would, then require the runtime to return that identity.
static const char *prepare_class_argument(const uintptr_t *m, const uint32_t *d, unsigned depth) {
    const uint16_t *g=class_generic_header(d);
    if(g[0]>g[2] || g[2]>63 || g[3] || d[8]>d[7]) return "unsupported exact-key class dependency context";
    const uintptr_t *arguments=m+(d[7]-d[8]);
    for(unsigned i=0;i<g[0];i++) {
        const char *error=prepare_argument((const void*)arguments[i],depth+1);
        if(error) return error;
    }
    Response response=generic(0,(const void *const*)arguments,d);
    return response.value==m && !response.state ? NULL : "exact-key dependency canonical identity differs";
}

static int capture_class(const uintptr_t *m, unsigned depth) {
    static uintptr_t empty_cache;
    if(!empty_cache) empty_cache=(uintptr_t)dlsym(RTLD_DEFAULT,"_objc_empty_cache");
    if(!empty_cache) REJECT("Objective-C empty cache is unavailable");
    if(!class_swift_metadata(m)) REJECT("class is not Swift class metadata");
    const uint32_t *d=(const void*)m[CLASS_DESCRIPTION];
    if(!cached((uintptr_t)d)) REJECT("class descriptor is outside shared cache");
    if((d[0]&31)!=16 || !(d[0]&128)) REJECT("not generic class metadata");
    // Resilient superclass (13), negative immediate members (12) and singleton/foreign initialization (0-1)
    // make bounds or members depend on run time; instance prefixes (5) are not in the 26B131 ABI.
    if((d[0]>>16)&((1u<<13)|(1u<<12)|(1u<<5)|3u)) REJECT("class bounds or initialization depend on run time");
    const uint16_t *g=class_generic_header(d);
    unsigned params=g[0], count=g[2];
    if(g[3] || !count || count>63 || params>count) REJECT("packs or extended class generic context");
    const unsigned char *param=(const void*)((const char*)d+60);
    for(unsigned i=0;i<params;i++) if(param[i]!=0x80) REJECT("non-key, pack or value class parameter");
    uint32_t negative=d[6], positive=d[7], immediate=d[8];
    uint32_t size=(uint32_t)m[CLASS_BOUNDS], point=(uint32_t)(m[CLASS_BOUNDS]>>32);
    if(point!=8*negative || size!=8*(negative+positive) || immediate>positive || positive<CLASS_HEADER)
        REJECT("class bounds differ from its descriptor");
    const uint32_t *p=(const void*)((const char*)(d+12)+(int32_t)d[12]);
    if(!(p[2]&1) || (p[2]&2)) REJECT("class pattern has no extra data or has trailing flags");
    const uint16_t *offsets=(const void*)((const char*)p+24), *extra=(const void*)((const char*)p+36);
    size_t total=negative+positive+(size_t)extra[0]+extra[1];
    if(total>8192) REJECT("class metadata extent exceeds supported size");
    const uintptr_t *arguments=m+(positive-immediate);
    Response again=generic(0,(const void *const*)arguments,d);
    if(again.value!=m || again.state) REJECT("metadata is incomplete or noncanonical");
    if(cached((uintptr_t)m)) {
        // A compiler prespecialization or a libswiftPrespecialized entry: its RO data is not laid out
        // after its bounds, and it is already the canonical answer. Report coverage, copy nothing.
        Name name=getname(m);
        if(!name.data || !name.length) REJECT("compiler metadata name unavailable");
        printf("{\"node\":%llu,\"status\":\"compiler_static\",\"canonical\":true,\"static_specialization\":true,\"descriptor\":%llu,\"name\":",
               (unsigned long long)m,(unsigned long long)d);
        string(name.data,name.length); puts("}");
        return 1;
    }
    // A key with a compiler canonical prespecialization has that static object as its identity once the
    // descriptor's list is registered; generating another would give the key two identities.
    uint32_t canonical_count=0;
    const int32_t *canonical=class_canonical_list(d,&canonical_count);
    for(uint32_t i=0;i<canonical_count;i++) {
        const uintptr_t *s=(const void*)((const char*)&canonical[i]+canonical[i]);
        unsigned same=1;
        for(unsigned j=0;j<count;j++) if(s[positive-immediate+j]!=arguments[j]) same=0;
        if(same) REJECT("key has a compiler canonical prespecialization");
    }
    const uintptr_t *ro=m+positive+offsets[0];
    const uint32_t *ivars=(const void*)ro[6];
    if(ivars && (ivars[0]!=32 || ivars[1]>4096)) REJECT("unsupported class ivar list");
    const uintptr_t *ancestors[64]; unsigned depth_count=0;
    for(const uintptr_t *s=(const void*)m[CLASS_SUPER];class_swift_metadata(s);s=(const void*)s[CLASS_SUPER]) {
        if(depth_count==64) REJECT("class hierarchy exceeds supported depth");
        if(!cached(s[CLASS_DESCRIPTION])) REJECT("class ancestor descriptor is outside shared cache");
        ancestors[depth_count++]=s;
    }
    for(unsigned i=params;i<count;i++) if(!cached(arguments[i])) {
        // As for values: keep the exact witness inputs so the constructor recorder can join the root to
        // its witness graph. Without the recorder the class cannot be exported; with it, the witness
        // tables become protocol-witness records and the class body is captured below.
        printf("{\"node\":%llu,\"status\":\"unsupported\",\"reason\":\"protocol witness dependency is outside shared cache\",\"descriptor\":%llu,\"type_arguments\":%u,\"key\":[%llu",
               (unsigned long long)m,(unsigned long long)d,params,(unsigned long long)d);
        for(unsigned j=0;j<count;j++) printf(",%llu",(unsigned long long)arguments[j]);
        puts("]}");
#ifndef SWIFT_WITNESS_GRAPH
        return 0;
#else
        break;
#endif
    }
    for(unsigned i=0;i<params;i++) if(!cached(arguments[i]) && !capture((const void*)arguments[i],depth+1)) {
        printf("{\"node\":%llu,\"status\":\"unsupported\",\"reason\":\"unsupported type argument dependency\",\"dependency\":%llu}\n",
               (unsigned long long)m,(unsigned long long)arguments[i]);
        return 0;
    }
    uintptr_t super=m[CLASS_SUPER];
    if(!super) REJECT("class has no superclass");
    if(!cached(super) && !capture((const void*)super,depth+1)) {
        printf("{\"node\":%llu,\"status\":\"unsupported\",\"reason\":\"unsupported superclass dependency\",\"dependency\":%llu}\n",
               (unsigned long long)m,(unsigned long long)super);
        return 0;
    }
    Name name=getname(m); Dl_info image={0};
    if(!name.data || !name.length || !dladdr(d,&image)) REJECT("type name or owner unavailable");
    printf("{\"node\":%llu,\"status\":\"captured\",\"abi_family\":\"generic-class\",\"name\":",(unsigned long long)m);
    string(name.data,name.length); printf(",\"owner\":"); string(image.dli_fname,strlen(image.dli_fname));
    printf(",\"key\":[%llu",(unsigned long long)d);
    for(unsigned i=0;i<count;i++) printf(",%llu",(unsigned long long)arguments[i]);
    printf("],\"canonical_list\":%s",canonical?"\"checked\"":"\"none\"");
    printf(",\"type_arguments\":%u,\"canonical\":true,\"address_point\":%u,\"superclass\":%llu,\"empty_cache\":%llu,\"words\":",
           params,point,(unsigned long long)super,(unsigned long long)empty_cache);
    words((const uintptr_t*)((const char*)m-point),total);
    printf(",\"ancestors\":[");
    for(unsigned i=0;i<depth_count;i++)
        printf("%s[%llu,%llu]",i?",":"",(unsigned long long)ancestors[i],(unsigned long long)ancestors[i][CLASS_DESCRIPTION]);
    putchar(']');
    if(ivars) {
        printf(",\"ivar_list\":%llu,\"ivars\":",(unsigned long long)ivars);
        words((const void*)ivars,1+4*(size_t)ivars[1]);
    }
    puts("}");
    return 1;
}

// After a class root is captured or verified: let Objective-C realize it the way any first message does,
// and compare what Objective-C then reports with the Swift metadata. A record served from the table
// reaches Objective-C only this way (nothing calls objc_readClassPair for it).
static void realize_class_root(size_t root, const uintptr_t *m) {
    typedef const char *(*GetName)(const void *);
    typedef const void *(*Self)(const void *, const void *);
    typedef const void *(*Register)(const char *);
    typedef size_t (*InstanceSize)(const void *);
    typedef const void *(*Superclass)(const void *);
    typedef const void **(*CopyIvars)(const void *, unsigned *);
    typedef ptrdiff_t (*IvarOffset)(const void *);
    GetName name=dlsym(RTLD_DEFAULT,"class_getName");
    Self send=dlsym(RTLD_DEFAULT,"objc_msgSend");
    Register selector=dlsym(RTLD_DEFAULT,"sel_registerName");
    InstanceSize size=dlsym(RTLD_DEFAULT,"class_getInstanceSize");
    Superclass super=dlsym(RTLD_DEFAULT,"class_getSuperclass");
    CopyIvars copy=dlsym(RTLD_DEFAULT,"class_copyIvarList");
    IvarOffset offset=dlsym(RTLD_DEFAULT,"ivar_getOffset");
    if(!m || m[0]<=0x7ff || !class_swift_metadata(m) || !cached(m[CLASS_DESCRIPTION])) return;
    if(!name || !send || !selector || !size || !super || !copy || !offset) {
        printf("{\"class_realized\":%zu,\"error\":\"Objective-C runtime entry points unavailable\"}\n",root);
        return;
    }
    const uint32_t *d=(const void*)m[CLASS_DESCRIPTION];
    // Unrealized: the data word still names the RO data inside the record (pattern ClassRODataOffset).
    int unrealized=0;
    if((d[0]&31)==16 && (d[0]&128)) {
        const uint32_t *p=(const void*)((const char*)(d+12)+(int32_t)d[12]);
        unrealized=(m[CLASS_DATA]&~(uintptr_t)7)==(uintptr_t)(m+d[7]+((const uint16_t*)((const char*)p+24))[0]);
    }
    const void *self=send(m,selector("self"));
    const char *objc_name=name(m);
    uint32_t swift_size=(uint32_t)m[CLASS_SIZE];
    unsigned count=0, matched=0;
    const void **ivars=copy(m,&count);
    for(unsigned i=0;i<count && i<d[9];i++) if((uintptr_t)offset(ivars[i])==m[d[10]+i]) matched++;
    free(ivars);
    printf("{\"class_realized\":%zu,\"metadata\":%llu,\"unrealized_before\":%s,\"self\":%s,\"superclass\":%s,"
           "\"instance_size\":%s,\"ivars\":%u,\"ivar_offsets\":%s,\"objc_name\":",
           root,(unsigned long long)m,unrealized?"true":"false",self==m?"true":"false",
           super(m)==(const void*)m[CLASS_SUPER]?"true":"false",
           size(m)==((swift_size+7)&~7u)?"true":"false",count,
           count==d[9] && matched==count?"true":"false");
    if(objc_name) string(objc_name,strlen(objc_name)); else printf("null");
    puts("}");
}
#endif
