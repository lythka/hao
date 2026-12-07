/* Admission order for a guest metadata graph (swmd_admit.h). */
#include "swmd_admit.h"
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
    unsigned n=a->n,accepted=0;
    *registered=*adopted=0;*published=false;
    unsigned *order=calloc(n?n:1,sizeof *order);
    if (!order) return false;
    /* 1: check against a private map, chained to the maps already published
     * so that an earlier map's object is reused and a duplicate is seen. */
    a->map->entries=a->entries;a->map->count=n;
    a->map->next=__atomic_load_n(&a->provider->head,__ATOMIC_ACQUIRE);
    hao_swmd_provider local={a->provider->magic,a->provider->version,a->provider->size,a->map};
    for (unsigned pass=0;pass<n && accepted<n;pass++) {
        unsigned before=accepted;
        for (unsigned i=0;i<n;i++) {
            if (a->ready[i] || !named_all(a,i,1)) continue;
            uintptr_t candidate=0;
            unsigned why=a->prepare(a->ctx,i,&candidate);
            if (why!=GR_OK) {a->ready[i]=2;a->why[i]=(uint8_t)why;continue;}
            const hao_swmd_graph_object *o=&a->view->objects[i];
            hao_swmd_provider_entry *entry=a->by_object[i];
            const uintptr_t *request=a->requests+o->key_start+1;
            const void *existing=hao_swmd_provider_find(a->provider,o->family,entry->constructor,entry->count,request);
            if (existing) {
                a->values[i]=(uintptr_t)existing;a->guest_keys[i]=1;a->ready[i]=1;order[accepted++]=i;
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
            a->values[i]=candidate;a->guest_keys[i]=1;a->ready[i]=1;order[accepted++]=i;
        }
        if (accepted==before) break;
    }
    /* 2: publish one map of the accepted objects, every value empty. */
    unsigned kept=0;
    for (unsigned k=0;k<n;k++) if (a->entries[k].value) kept++;
    hao_swmd_provider_entry *entries=kept?calloc(kept,sizeof *entries):NULL;
    if (kept && !entries) {free(order);return false;}
    memset(a->by_object,0,n*sizeof *a->by_object);
    for (unsigned k=0,m=0;k<n;k++) if (a->entries[k].value) {
        entries[m]=a->entries[k];entries[m].value=NULL;
        a->by_object[a->object_of[k]]=&entries[m++];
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
        if (!entry) {(*registered)++;continue;}    /* an earlier map's object */
        const hao_swmd_graph_object *o=&a->view->objects[i];
        uintptr_t candidate=a->values[i];
        bool ok=true;
        if (o->family==HAO_SWMD_PACK) {
            /* Every element registered (named_all at check time, refusals
             * since then withdrew this one): Swift's pack, then the words
             * naming it. Answers nothing, so counted but not adopted. */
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
            __atomic_store_n(&entry->value,(const void *)value,__ATOMIC_RELEASE);
            if (a->settled) a->settled[i]=1;
            (*registered)++;
            continue;
        }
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
