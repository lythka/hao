/* Admission order for a guest metadata graph (swmd_admit.h). */
#include "swmd_admit.h"
#include <sched.h>
#include <stdlib.h>
#include <string.h>

/* Every object this one names (keys and relocations) is in state `state`. */
static bool named_all(const hao_swmd_admission *a, unsigned object, uint8_t state)
{
    const hao_swmd_graph_object *o=&a->view->objects[object];
    for (unsigned j=0;j<o->key_count;j++) {
        const hao_swmd_graph_ref *r=&a->view->keys[o->key_start+j];
        if (r->kind==HAO_SWMD_REF_OBJECT && a->ready[r->index]!=state) return false;
    }
    for (unsigned j=0;j<o->relocation_count;j++) {
        const hao_swmd_graph_ref *r=&a->view->relocations[o->relocation_start+j].reference;
        if (r->kind==HAO_SWMD_REF_OBJECT && a->ready[r->index]!=state) return false;
    }
    return true;
}

bool hao_swmd_admit(hao_swmd_admission *a, unsigned *registered, unsigned *adopted, bool *published)
{
    unsigned n=a->n,m=a->entry_count?a->entry_count:n,accepted=0;
    *registered=*adopted=0;*published=false;
    unsigned *order=calloc(n?n:1,sizeof *order);
    if (!order) return false;
    /* 1: check against a private map, chained to the maps already published
     * so that an earlier map's object is reused and a duplicate is seen. */
    a->map->entries=a->entries;a->map->count=m;
    a->map->next=__atomic_load_n(&a->provider->head,__ATOMIC_ACQUIRE);
    hao_swmd_provider local={a->provider->magic,a->provider->version,a->provider->size,a->map};
    for (unsigned pass=0;pass<n && accepted<n;pass++) {
        unsigned before=accepted;
        for (unsigned i=0;i<n;i++) {
            if (a->ready[i] || !named_all(a,i,1)) continue;
            uintptr_t candidate=0;
            bool guest_key=false;
            unsigned why=a->prepare(a->ctx,i,&candidate,&guest_key);
            const hao_swmd_graph_object *o=&a->view->objects[i];
            /* Only a pack may lack a guest key (it answers nothing); its bit
             * stays its elements' and passes to what names it (prepare). */
            if (why==GR_OK && !guest_key && o->family!=HAO_SWMD_PACK) why=GR_NO_GUEST_KEY;
            if (why!=GR_OK) {a->ready[i]=2;a->why[i]=(uint8_t)why;continue;}
            hao_swmd_provider_entry *entry=a->by_object[i];
            const uintptr_t *request=a->requests+o->key_start+1;
            const void *existing=hao_swmd_provider_find(a->provider,o->family,entry->constructor,entry->count,request);
            if (existing) {
                a->values[i]=(uintptr_t)existing;a->guest_keys[i]=guest_key;a->ready[i]=1;order[accepted++]=i;
                if (a->settled) a->settled[i]=1;
                continue;
            }
            /* After launch only Swift's registration can make an object
             * canonical (swmd_admit.h): nothing else may be published. */
            if (a->late && o->family!=HAO_SWMD_GENERIC && o->family!=HAO_SWMD_PACK) {a->ready[i]=2;a->why[i]=GR_LATE;continue;}
            if (hao_swmd_provider_find(&local,o->family,entry->constructor,entry->count,request)) {
                a->ready[i]=2;a->why[i]=GR_DUPLICATE;continue;
            }
            why=a->shape(a->ctx,i,request);
            if (why!=GR_OK) {a->ready[i]=2;a->why[i]=(uint8_t)why;continue;}
            entry->value=(const void *)candidate;
            /* Swift's cache first asks in the request's form: that lookup
             * must answer this object, or Swift would construct the type. */
            if (o->family==HAO_SWMD_GENERIC &&
                hao_swmd_provider_find(&local,HAO_SWMD_GENERIC,entry->constructor,0,request)!=(const void *)candidate) {
                entry->value=NULL;a->ready[i]=2;a->why[i]=GR_SWIFT;continue;
            }
            a->values[i]=candidate;a->guest_keys[i]=guest_key;a->ready[i]=1;order[accepted++]=i;
        }
        if (accepted==before) break;
    }
    /* 2: publish one map of the accepted objects, every value empty. Pack
     * objects answer no lookup (no family asks for them): they stay out, so
     * a pass that accepts only packs publishes and retains nothing. */
    unsigned kept=0;
    for (unsigned k=0;k<m;k++) if (a->entries[k].value && a->entries[k].family!=HAO_SWMD_PACK) kept++;
    hao_swmd_provider_entry *entries=kept?calloc(kept,sizeof *entries):NULL;
    if (kept && !entries) {free(order);return false;}
    memset(a->by_object,0,n*sizeof *a->by_object);
    for (unsigned k=0,used=0;k<m;k++) if (a->entries[k].value && a->entries[k].family!=HAO_SWMD_PACK) {
        entries[used]=a->entries[k];entries[used].value=NULL;
        a->by_object[a->object_of[k]]=&entries[used++];
    }
    free(a->entries);a->entries=entries;
    if (kept) {
        a->map->entries=entries;a->map->count=kept;
        const hao_swmd_provider_map *head=__atomic_load_n(&a->provider->head,__ATOMIC_ACQUIRE);
        do {a->map->next=head;} while (!__atomic_compare_exchange_n(&a->provider->head,&head,a->map,false,
                                                                 __ATOMIC_RELEASE,__ATOMIC_ACQUIRE));
        *published=true;
    }
    /* 3: set each value when everything it names is registered; register. */
    for (unsigned k=0;k<accepted;k++) {
        unsigned i=order[k];
        if (a->ready[i]!=1) continue;
        hao_swmd_provider_entry *entry=a->by_object[i];
        const hao_swmd_graph_object *o=&a->view->objects[i];
        uintptr_t candidate=a->values[i];
        bool ok=true;
        if (o->family==HAO_SWMD_PACK) {
            /* Every element registered (named_all at check time, refusals
             * since then withdrew this one): Swift's pack, then the words
             * naming it, which may be keys of the published map: their
             * entries' values are still empty, and lookups read key words
             * only behind a nonempty value (swmd_admit.h). Answers nothing,
             * so counted but not adopted. */
            uintptr_t value=0;
            if (!a->settle || !a->settle(a->ctx,i,candidate,&value) || !value) {
                a->ready[i]=2;a->why[i]=GR_PACK;
                for (unsigned l=k+1;l<accepted;l++) {
                    unsigned d=order[l];
                    if (a->ready[d]==1 && !named_all(a,d,1)) {a->ready[d]=2;a->why[d]=GR_DEPENDENCY;}
                }
                continue;
            }
            a->values[i]=value;
            if (a->settled) a->settled[i]=1;
            (*registered)++;
            continue;
        }
        if (!entry) {(*registered)++;continue;}    /* an earlier map's object */
        unsigned refused=a->publish?a->publish(a->ctx,i,candidate):GR_OK;
        if (refused==GR_OK) __atomic_store_n(&entry->value,(const void *)candidate,__ATOMIC_RELEASE);
        ok=refused==GR_OK;
        if (ok && o->family==HAO_SWMD_GENERIC) {
            uintptr_t state=0;
            const void *answer=a->enroll(a->ctx,i,entry->constructor,a->requests+o->key_start+1,&state);
            ok=answer==(const void *)candidate && !state;
        }
        if (!ok) {
            __atomic_store_n(&entry->value,NULL,__ATOMIC_RELEASE);
            a->ready[i]=2;a->why[i]=(uint8_t)(refused!=GR_OK?refused:GR_SWIFT);
            /* Later in the order: objects that name a refused one. Their
             * values were never set. */
            for (unsigned l=k+1;l<accepted;l++) {
                unsigned d=order[l];
                if (a->ready[d]==1 && !named_all(a,d,1)) {a->ready[d]=2;a->why[d]=GR_DEPENDENCY;}
            }
            continue;
        }
        (*adopted)++;(*registered)++;
        if (a->settled) a->settled[i]=1;
        if (a->adopted) a->adopted(a->ctx,candidate);
    }
    free(order);
    return true;
}

/* ---- at first request (swmd_admit.h) ---- */

static uint8_t state_of(const hao_swmd_admission *a, unsigned i) { return __atomic_load_n(&a->ready[i], __ATOMIC_ACQUIRE); }

unsigned hao_swmd_admit_defer(hao_swmd_admission *a)
{
    unsigned n=a->n,deferred=0,top=0;
    uint8_t *needed=calloc(n?n:1,1);
    unsigned *stack=calloc(n?n:1,sizeof *stack);
    if (!needed || !stack) {free(needed);free(stack);return 0;}    /* nothing deferred: launch admits all */
    for (unsigned i=0;i<n;i++) if (a->view->objects[i].family!=HAO_SWMD_GENERIC && !needed[i]) {
        needed[i]=1;stack[top++]=i;
        while (top) {
            const hao_swmd_graph_object *o=&a->view->objects[stack[--top]];
            for (unsigned j=0;j<o->key_count+o->relocation_count;j++) {
                const hao_swmd_graph_ref *r=j<o->key_count?&a->view->keys[o->key_start+j]:
                    &a->view->relocations[o->relocation_start+j-o->key_count].reference;
                if (r->kind==HAO_SWMD_REF_OBJECT && !needed[r->index]) {needed[r->index]=1;stack[top++]=r->index;}
            }
        }
    }
    for (unsigned i=0;i<n;i++) if (!needed[i] && !a->ready[i]) {a->ready[i]=HAO_SWMD_DEFERRED;a->why[i]=GR_DEFERRED;deferred++;}
    free(needed);free(stack);
    return deferred;
}

/* A key word as the index holds it. */
static uint64_t normal(const hao_swmd_graph_ref *r)
{
    if (r->kind==HAO_SWMD_REF_OBJECT) return (uint64_t)HAO_SWMD_REF_OBJECT<<56|r->index;
    if (r->kind==HAO_SWMD_REF_COUNT) return (uint64_t)HAO_SWMD_REF_COUNT<<56|r->offset;   /* a shape-class length */
    if ((r->kind!=HAO_SWMD_REF_GUEST && r->kind!=HAO_SWMD_REF_CACHE && r->kind!=HAO_SWMD_REF_SCALAR) ||
        r->offset>>56) return 0;
    return (uint64_t)r->kind<<56|r->offset;
}
static uint64_t mix(uint64_t h, uint64_t w) { h^=w;h*=0x100000001b3ull;return h^h>>29; }
static uint32_t key_hash(uint64_t constructor, const uint64_t *types, unsigned count)
{
    uint64_t h=mix(0xcbf29ce484222325ull,constructor);
    for (unsigned i=0;i<count;i++) h=mix(h,types[i]);
    return (uint32_t)(h*0x9e3779b97f4a7c15ull>>32);
}
static uint32_t constructor_slot(const hao_swmd_key_index *x, uint64_t constructor)
{
    uint32_t at=(uint32_t)(constructor*0x9e3779b97f4a7c15ull>>32)&x->cmask;
    while (x->constructors[at] && x->constructors[at]!=constructor) at=(at+1)&x->cmask;
    return at;
}
/* What object I names: its J-th reference, keys first; NULL unless an object. */
static const hao_swmd_graph_ref *named(const hao_swmd_admission *a, unsigned i, unsigned j)
{
    const hao_swmd_graph_object *o=&a->view->objects[i];
    const hao_swmd_graph_ref *r=j<o->key_count?&a->view->keys[o->key_start+j]:
        &a->view->relocations[o->relocation_start+j-o->key_count].reference;
    return r->kind==HAO_SWMD_REF_OBJECT?r:NULL;
}
static unsigned references(const hao_swmd_admission *a, unsigned i)
{
    return a->view->objects[i].key_count+a->view->objects[i].relocation_count;
}
static void refuse(hao_swmd_admission *a, unsigned i, unsigned why)
{
    a->why[i]=(uint8_t)why;__atomic_store_n(&a->ready[i],HAO_SWMD_REFUSED,__ATOMIC_RELEASE);
}
/* An object's host, or itself: what is decided as one. */
static unsigned unit(const hao_swmd_admission *a, unsigned i) { return a->host && a->host[i]?a->host[i]-1:i; }

/* Objects on or behind a cycle of references can never be admitted (every
 * object needs what it names first) and would make two owners wait for each
 * other: refuse them. Kahn's order over every object; then the companions'
 * hosts (swmd_admit.h) and the same order over hosts with their companions. */
static bool order_hosts(hao_swmd_admission *a, const unsigned *order, unsigned ordered, const unsigned *start,
                        const unsigned *users)
{
    unsigned n=a->n;
    a->host=calloc(n?n:1,sizeof *a->host);a->companions=calloc(n?n:1,sizeof *a->companions);
    a->next=calloc(n?n:1,sizeof *a->next);
    unsigned *pending=calloc(n?n:1,sizeof *pending),*waiting=calloc(n?n:1,sizeof *waiting),
             *queue=calloc(n?n:1,sizeof *queue),*stuck=calloc(n?n:1,sizeof *stuck),head=0,tail=0,parked=0;
    uint8_t *done=calloc(n?n:1,1);
    bool ok=a->host && a->companions && a->next && pending && waiting && queue && stuck && done;
    if (!ok) goto out;
    for (unsigned k=0;k<ordered;k++) {                     /* what an object names comes first */
        unsigned i=order[k];
        if (a->view->objects[i].family==HAO_SWMD_GENERIC || state_of(a,i)!=HAO_SWMD_DEFERRED) continue;
        for (unsigned j=1;j<a->view->objects[i].key_count && !a->host[i];j++) {
            const hao_swmd_graph_ref *r=named(a,i,j);
            if (!r || state_of(a,r->index)!=HAO_SWMD_DEFERRED) continue;
            a->host[i]=a->view->objects[r->index].family==HAO_SWMD_GENERIC?r->index+1:a->host[r->index];
        }
        if (!a->host[i]) {refuse(a,i,GR_DEPENDENCY);continue;}
        a->next[i]=a->companions[a->host[i]-1];a->companions[a->host[i]-1]=i+1;
    }
    /* PENDING: an object's references outside its unit not yet ordered;
     * WAITING: a host's companions with any. */
    for (unsigned k=0;k<ordered;k++) {
        unsigned i=order[k];
        for (unsigned j=0;j<references(a,i);j++) {
            const hao_swmd_graph_ref *r=named(a,i,j);
            if (r && unit(a,r->index)!=unit(a,i)) pending[i]++;
        }
        if (pending[i] && a->host[i]) waiting[a->host[i]-1]++;
    }
    for (unsigned k=0;k<ordered;k++) {
        unsigned i=order[k];
        if (a->host[i] || pending[i]) continue;
        if (waiting[i]) stuck[parked++]=i; else {done[i]=1;queue[tail++]=i;}
    }
    for (unsigned at=0;;) {
        while (head<tail) {
            unsigned h=queue[head++];
            for (unsigned m=h+1;m;m=m==h+1?a->companions[h]:a->next[m-1])
                for (unsigned k=start[m-1];k<start[m];k++) {
                    unsigned u=users[k],v=unit(a,u);
                    if (v==h || !pending[u] || --pending[u]) continue;
                    if (u!=v) waiting[v]--;
                    if (done[v] || pending[v]) continue;
                    if (!waiting[v]) {done[v]=1;queue[tail++]=v;}
                    else if (u==v) stuck[parked++]=v;
                }
        }
        /* Only hosts waiting for what their companions name are left: the
         * first gives those companions up. One always exists: in the order of
         * single objects, the first not yet done waits for nothing itself. */
        while (at<parked && done[stuck[at]]) at++;
        if (at==parked) break;
        unsigned h=stuck[at++];
        for (unsigned m=a->companions[h];m;m=a->next[m-1]) if (pending[m-1]) {pending[m-1]=0;refuse(a,m-1,GR_DEPENDENCY);}
        waiting[h]=0;done[h]=1;queue[tail++]=h;
    }
out:
    free(pending);free(waiting);free(queue);free(stuck);free(done);
    return ok;
}
static bool refuse_cycles(hao_swmd_admission *a)
{
    unsigned n=a->n,head=0,tail=0;
    unsigned *pending=calloc(n?n:1,sizeof *pending),*queue=calloc(n?n:1,sizeof *queue),*start=calloc(n+1,sizeof *start),
             *fill=calloc(n?n:1,sizeof *fill),*users=NULL;
    size_t edges=0;
    bool ok=false;
    if (!pending || !queue || !start || !fill) goto out;
    for (unsigned i=0;i<n;i++)
        for (unsigned j=0;j<references(a,i);j++) {
            const hao_swmd_graph_ref *r=named(a,i,j);
            if (r) {pending[i]++;start[r->index+1]++;edges++;}
        }
    for (unsigned i=0;i<n;i++) start[i+1]+=start[i];
    users=calloc(edges?edges:1,sizeof *users);
    if (!users) goto out;
    memcpy(fill,start,n*sizeof *fill);
    for (unsigned i=0;i<n;i++)
        for (unsigned j=0;j<references(a,i);j++) {
            const hao_swmd_graph_ref *r=named(a,i,j);
            if (r) users[fill[r->index]++]=i;
        }
    for (unsigned i=0;i<n;i++) if (!pending[i]) queue[tail++]=i;
    while (head<tail) {
        unsigned v=queue[head++];
        for (unsigned k=start[v];k<start[v+1];k++) if (!--pending[users[k]]) queue[tail++]=users[k];
    }
    for (unsigned i=0;i<n;i++) if (pending[i] && state_of(a,i)!=HAO_SWMD_ACCEPTED) refuse(a,i,GR_DEPENDENCY);
    ok=!a->by_object || order_hosts(a,queue,tail,start,users);
out:
    free(pending);free(queue);free(start);free(fill);free(users);
    return ok;
}

static bool index_build(hao_swmd_admission *a)
{
    hao_swmd_key_index *x=&a->index;
    if (!refuse_cycles(a)) return false;
    unsigned generic=0;
    for (unsigned i=0;i<a->n;i++) generic+=a->view->objects[i].family==HAO_SWMD_GENERIC;
    uint32_t size=16;
    while (size<2u*generic) size<<=1;
    x->slots=calloc(size,sizeof *x->slots);x->mask=size-1;
    x->constructors=calloc(size,sizeof *x->constructors);x->types=calloc(size,sizeof *x->types);x->cmask=size-1;
    if (!x->slots || !x->constructors || !x->types) return false;
    for (unsigned i=0;i<a->n;i++) {
        const hao_swmd_graph_object *o=&a->view->objects[i];
        if (o->family!=HAO_SWMD_GENERIC || o->types+1>o->key_count) continue;
        uint64_t words[64],constructor=normal(&a->view->keys[o->key_start]);
        bool ok=constructor && (constructor>>56==HAO_SWMD_REF_GUEST || constructor>>56==HAO_SWMD_REF_CACHE);
        for (unsigned j=0;ok && j<o->types;j++) ok=(words[j]=normal(&a->view->keys[o->key_start+1+j]))!=0;
        if (!ok) continue;
        uint32_t c=constructor_slot(x,constructor);
        if (x->constructors[c] && x->types[c]!=o->types) continue;   /* one descriptor, one argument count */
        x->constructors[c]=constructor;x->types[c]=o->types;
        uint32_t at=key_hash(constructor,words,o->types)&x->mask;
        while (x->slots[at]) at=(at+1)&x->mask;
        x->slots[at]=i+1;
    }
    return true;
}
static bool index_ready(hao_swmd_admission *a)
{
    int state=__atomic_load_n(&a->index_state,__ATOMIC_ACQUIRE),none=0;
    if (state==2) return true;
    if (state==3) return false;
    if (state==0 && __atomic_compare_exchange_n(&a->index_state,&none,1,false,__ATOMIC_ACQ_REL,__ATOMIC_ACQUIRE)) {
        bool built=index_build(a);
        __atomic_store_n(&a->index_state,built?2:3,__ATOMIC_RELEASE);
        return built;
    }
    /* Another owner builds it: computation only (no Swift call, no lock). */
    while ((state=__atomic_load_n(&a->index_state,__ATOMIC_ACQUIRE))==1) sched_yield();
    return state==2;
}

static bool ensure(hao_swmd_admission *a, unsigned d, unsigned depth);
/* Every object that object I names (keys and relocations) is canonical. */
static bool named_canonical(hao_swmd_admission *a, unsigned i, unsigned depth)
{
    const hao_swmd_graph_object *o=&a->view->objects[i];
    for (unsigned j=0;j<o->key_count+o->relocation_count;j++) {
        const hao_swmd_graph_ref *r=j<o->key_count?&a->view->keys[o->key_start+j]:
            &a->view->relocations[o->relocation_start+j-o->key_count].reference;
        if (r->kind==HAO_SWMD_REF_OBJECT && !ensure(a,r->index,depth+1)) return false;
    }
    return true;
}
/* Generic object D, named by the one being decided, is canonical: asked of
 * Swift without blocking (the request's owner, perhaps this thread, decides
 * it through its own hook call) and answered as exactly D's object. A witness
 * or auxiliary object was published at launch or is its host's companion. */
static bool ensure(hao_swmd_admission *a, unsigned d, unsigned depth)
{
    uint8_t state=state_of(a,d);
    if (state==HAO_SWMD_ACCEPTED) return true;
    const hao_swmd_graph_object *o=&a->view->objects[d];
    /* A companion is decided with its host, before the host is accepted. */
    if (o->family!=HAO_SWMD_GENERIC)
        return depth<=64 && state!=HAO_SWMD_REFUSED && a->host && a->host[d] && ensure(a,a->host[d]-1,depth+1) &&
               state_of(a,d)==HAO_SWMD_ACCEPTED;
    if (depth>64 || state==HAO_SWMD_REFUSED || !a->request || !a->enroll) return false;
    /* Its key's objects first: they are words of its request. */
    for (unsigned j=1;j<o->key_count;j++) {
        const hao_swmd_graph_ref *r=&a->view->keys[o->key_start+j];
        if (r->kind==HAO_SWMD_REF_OBJECT && !ensure(a,r->index,depth+1)) return false;
    }
    uintptr_t key[64],swift_state=0;
    if (!a->request(a->ctx,d,key)) return false;
    /* DECIDING: another thread is D's owner, inside Swift's allocation of D;
     * this request waits for that allocation (never for a completion: it does
     * not block) and gets that thread's decision. */
    const void *answer=a->enroll(a->ctx,d,key[0],key+1,&swift_state);
    if (state_of(a,d)==HAO_SWMD_ACCEPTED && answer==(const void *)a->values[d] && !swift_state) return true;
    /* Swift has its own object for D (or is completing one): D can never be
     * admitted, nor anything naming it. */
    for (uint8_t expected=state_of(a,d);expected==HAO_SWMD_DEFERRED || expected==HAO_SWMD_UNTRIED;)
        if (__atomic_compare_exchange_n(&a->ready[d],&expected,HAO_SWMD_REFUSED,false,__ATOMIC_ACQ_REL,__ATOMIC_ACQUIRE)) {
            a->why[d]=GR_SWIFT;break;
        }
    return false;
}

/* Whether REQUEST (object I's key words after its constructor, as prepare
 * resolved them) is the key Swift asks for with ARGUMENTS: GR_OK, or which
 * part differs. Type arguments compare by address; witness arguments by
 * conformance (their first word), as Swift's generic cache compares keys; a
 * record with parameter packs word for word (swmd_pack.h). Reads only. */
static unsigned key_compare(const hao_swmd_admission *a, unsigned i, const uintptr_t *request,
                            const void *const *arguments)
{
    const hao_swmd_graph_object *o=&a->view->objects[i];
    for (unsigned j=0;j+1<o->key_count;j++) {
        uintptr_t mine=request[j],theirs=(uintptr_t)arguments[j];
        if (j>=o->types && !(a->exact && a->exact[i])) {
            if (!mine || !theirs) return GR_WITNESS_ARGUMENTS;
            mine=*(const uintptr_t *)mine;theirs=*(const uintptr_t *)theirs;
        }
        if (mine!=theirs) return j<o->types?GR_KEY_MISMATCH:GR_WITNESS_ARGUMENTS;
    }
    return GR_OK;
}

/* Host T's companions, T's value final and T not yet returned to anyone: each
 * is checked as at launch and its value set. First all values, then every
 * state: whoever finds one accepted finds the others answered. */
static void admit_companions(hao_swmd_admission *a, unsigned t)
{
    for (bool again=true;again;) {
        again=false;
        for (unsigned m=a->companions[t];m;m=a->next[m-1]) {
            unsigned i=m-1,why=GR_OK;
            if (state_of(a,i)!=HAO_SWMD_DEFERRED) continue;
            bool wait=false;
            for (unsigned j=0;j<references(a,i) && why==GR_OK;j++) {
                const hao_swmd_graph_ref *r=named(a,i,j);
                if (!r || r->index==t) continue;
                if (unit(a,r->index)==t) {                 /* another companion: first that one */
                    uint8_t state=state_of(a,r->index);
                    if (state==HAO_SWMD_REFUSED) why=GR_DEPENDENCY;
                    else if (state!=HAO_SWMD_PUBLISHING) wait=true;
                } else if (!ensure(a,r->index,1)) why=GR_DEPENDENCY;
            }
            if (why==GR_OK && wait) continue;
            const hao_swmd_graph_object *o=&a->view->objects[i];
            hao_swmd_provider_entry *entry=a->by_object[i];
            const uintptr_t *request=a->requests+o->key_start+1;
            uintptr_t candidate=0;
            bool guest_key=false;
            if (why==GR_OK && !entry) why=GR_DEPENDENCY;
            if (why==GR_OK && (why=a->prepare(a->ctx,i,&candidate,&guest_key))==GR_OK && !guest_key) why=GR_NO_GUEST_KEY;
            if (why==GR_OK && hao_swmd_provider_find(a->provider,o->family,entry->constructor,entry->count,request))
                why=GR_DUPLICATE;
            if (why==GR_OK) why=a->shape(a->ctx,i,request);
            again=true;
            if (why!=GR_OK) {refuse(a,i,why);continue;}
            a->values[i]=candidate;a->guest_keys[i]=guest_key;a->why[i]=GR_OK;
            __atomic_store_n(&entry->value,(const void *)candidate,__ATOMIC_RELEASE);
            __atomic_store_n(&a->ready[i],HAO_SWMD_PUBLISHING,__ATOMIC_RELEASE);
        }
    }
    for (unsigned m=a->companions[t];m;m=a->next[m-1]) {
        if (state_of(a,m-1)!=HAO_SWMD_PUBLISHING) {
            if (state_of(a,m-1)!=HAO_SWMD_REFUSED) refuse(a,m-1,GR_DEPENDENCY);
            continue;
        }
        if (a->settled) a->settled[m-1]=1;
        __atomic_store_n(&a->ready[m-1],HAO_SWMD_ACCEPTED,__ATOMIC_RELEASE);
        if (a->adopted) a->adopted(a->ctx,a->values[m-1]);
    }
}

/* Object I, whose constructor and type arguments are the request's, decided
 * for this request by its key's allocating owner. False: I is not this key's
 * record (another conformance) or cannot be decided here; the caller looks
 * further. True: *ANSWER is the decision (NULL when refused). */
static bool admit_object(hao_swmd_admission *a, unsigned object, const void *const *arguments, bool *decided,
                         const void **answer)
{
    *answer=0;
    uint8_t state=state_of(a,object);
    const hao_swmd_graph_object *o=&a->view->objects[object];
    const uintptr_t *request=a->requests+o->key_start+1;
    /* Accepted: its request words are final (written before ACCEPTED was
     * released); it answers only its own complete key. */
    if (state==HAO_SWMD_ACCEPTED) {
        if (key_compare(a,object,request,arguments)!=GR_OK) return false;
        *answer=(const void *)a->values[object];
        return true;
    }
    if ((state!=HAO_SWMD_DEFERRED && state!=HAO_SWMD_UNTRIED) ||
        !__atomic_compare_exchange_n(&a->ready[object],&state,HAO_SWMD_DECIDING,false,__ATOMIC_ACQ_REL,__ATOMIC_ACQUIRE))
        return false;
    unsigned why=GR_OK;
    uintptr_t candidate=0;
    bool guest_key=false;
    if (!named_canonical(a,object,0)) why=GR_DEPENDENCY;
    else if ((why=a->prepare(a->ctx,object,&candidate,&guest_key))==GR_OK && !guest_key) why=GR_NO_GUEST_KEY;
    else if (why==GR_OK) {
        /* The record's key, as prepare resolved it, is this request's. */
        if (key_compare(a,object,request,arguments)!=GR_OK) {
            /* Another key (the record's conformances differ from this
             * request's): the record stays undecided for its own key. Its
             * storage was written but never handed out. */
            __atomic_store_n(&a->ready[object],state,__ATOMIC_RELEASE);
            return false;
        }
        why=a->shape(a->ctx,object,request);
        /* Ready for use by others before it is returned (a class record is
         * registered with the Objective-C runtime, as Swift's completion does). */
        if (why==GR_OK && a->publish) why=a->publish(a->ctx,object,candidate);
    }
    *decided=true;
    if (why!=GR_OK) {
        a->why[object]=(uint8_t)why;
        __atomic_store_n(&a->ready[object],HAO_SWMD_REFUSED,__ATOMIC_RELEASE);
        return true;
    }
    a->values[object]=candidate;a->guest_keys[object]=guest_key;a->why[object]=GR_OK;
    if (a->settled) a->settled[object]=1;
    if (a->companions && a->companions[object]) {
        __atomic_store_n(&a->ready[object],HAO_SWMD_PUBLISHING,__ATOMIC_RELEASE);
        admit_companions(a,object);
    }
    __atomic_store_n(&a->ready[object],HAO_SWMD_ACCEPTED,__ATOMIC_RELEASE);
    if (a->adopted) a->adopted(a->ctx,candidate);
    *answer=(const void *)candidate;
    return true;
}

const void *hao_swmd_admit_request(hao_swmd_admission *a, uintptr_t descriptor, const void *const *arguments,
                                   bool *decided)
{
    *decided=false;
    hao_swmd_graph_ref ref;
    if (!a->normalize || !a->normalize(a->ctx,descriptor,&ref) || !index_ready(a)) return 0;
    const hao_swmd_key_index *x=&a->index;
    uint64_t constructor=normal(&ref);
    if (!constructor) return 0;
    uint32_t c=constructor_slot(x,constructor);
    if (!x->constructors[c]) return 0;                    /* no record has this constructor */
    unsigned types=x->types[c];
    uint64_t words[64];
    for (unsigned j=0;j<types;j++)
        if (!arguments || !a->normalize(a->ctx,(uintptr_t)arguments[j],&ref) || !(words[j]=normal(&ref))) return 0;
    /* Every record with this constructor and these type arguments, until one
     * is this complete key's: records differing only in witness arguments
     * share the type index. */
    for (uint32_t at=key_hash(constructor,words,types)&x->mask;x->slots[at];at=(at+1)&x->mask) {
        unsigned i=x->slots[at]-1;
        const hao_swmd_graph_object *o=&a->view->objects[i];
        if (normal(&a->view->keys[o->key_start])!=constructor) continue;
        unsigned j=0;
        while (j<types && normal(&a->view->keys[o->key_start+1+j])==words[j]) j++;
        const void *answer;
        if (j==types && admit_object(a,i,arguments,decided,&answer)) return answer;
    }
    return 0;
}
