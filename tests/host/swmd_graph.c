#include "hao/swmd_graph.h"
#include <assert.h>
#include <stdio.h>
#include <string.h>
struct fixture {
    hao_swmd_graph_header header;
    hao_swmd_graph_image images[1];
    hao_swmd_graph_object objects[1];
    hao_swmd_graph_ref keys[2];
    hao_swmd_graph_relocation relocations[1];
    uint64_t data[8];
};
static void seal(struct fixture *f)
{
    f->header.base.payload_hash=hao_swmd_hash(f,sizeof *f);
}
int main(void)
{
    struct fixture good={0};
    hao_swmd_identity identity={0};hao_swmd_graph_view view;
    hao_swmd_graph_header *h=&good.header;
    memcpy(h->base.magic,HAO_SWMD_MAGIC,8);
    h->base.version=2;h->base.header_size=sizeof *h;h->base.file_size=sizeof good;
    h->base.records=1;h->images=1;h->keys=2;h->relocations=1;h->provider_offset=4096;
    h->images_offset=offsetof(struct fixture,images);h->objects_offset=offsetof(struct fixture,objects);
    h->keys_offset=offsetof(struct fixture,keys);h->relocations_offset=offsetof(struct fixture,relocations);
    h->data_offset=offsetof(struct fixture,data);
    good.objects[0]=(hao_swmd_graph_object){HAO_SWMD_GENERIC,0,2,1,0,1,0,64,16};
    good.keys[0]=(hao_swmd_graph_ref){HAO_SWMD_REF_NATIVE,0,32,0};
    good.keys[1]=(hao_swmd_graph_ref){HAO_SWMD_REF_GUEST,0,64,0};
    good.relocations[0]=(hao_swmd_graph_relocation){8,{HAO_SWMD_REF_LOCAL,0,32,0}};
    seal(&good);
    assert(hao_swmd_graph_validate(&good,sizeof good,&identity,&view));
    for(size_t n=0;n<sizeof good;n++)assert(!hao_swmd_graph_validate(&good,n,&identity,&view));
#define BAD(change) do {struct fixture f=good;change;seal(&f);assert(!hao_swmd_graph_validate(&f,sizeof f,&identity,&view));}while(0)
    BAD(f.header.base.version=1);
    BAD(f.header.base.records=0);
    BAD(f.header.data_offset++);
    BAD(f.header.provider_offset++);
    BAD(f.header.base.identity.cache[0]=1);
    BAD(f.objects[0].data_size=UINT64_MAX);
    BAD(f.objects[0].address_point=64);
    BAD(f.objects[0].key_start=1);
    BAD(f.objects[0].types=2);
    BAD(f.keys[0].index=1);
    BAD(f.keys[1].kind=HAO_SWMD_REF_LOCAL);
    BAD(f.relocations[0].offset=57);
    BAD(f.relocations[0].reference.offset=64);
    BAD(f.relocations[0].reference.kind=HAO_SWMD_REF_OBJECT;f.relocations[0].reference.index=1;f.relocations[0].reference.offset=0);
    BAD(f.data[1]=42);
    puts("PASS: complete graph extent, identity, relocation and truncation admission");
    return 0;
}
