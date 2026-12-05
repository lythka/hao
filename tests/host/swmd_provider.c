#include "hao/swmd_provider.h"
#include <assert.h>
#include <pthread.h>
#include <stdio.h>
#include <stdlib.h>

static hao_swmd_provider provider={HAO_SWMD_PROVIDER_MAGIC,HAO_SWMD_PROVIDER_VERSION,sizeof(hao_swmd_provider),0};
static uintptr_t argument=17;
static int value,done;
static uintptr_t pending_arguments[128];
static hao_swmd_provider_entry entries[128];
static hao_swmd_provider_map maps[128];
static void *reader(void *unused)
{
    (void)unused;
    do {
        for (unsigned i=0;i<128;i++) {
            const void *found=hao_swmd_provider_find(&provider,HAO_SWMD_AUXILIARY,i+1,1,&argument);
            assert(!found || found==&value);
        }
    } while (!__atomic_load_n(&done,__ATOMIC_ACQUIRE));
    return 0;
}
int main(void)
{
    uintptr_t witness_a[1]={55},witness_b[1]={55},witness_other[1]={56};
    uintptr_t normalized[2]={17,55},args[2]={17,(uintptr_t)witness_a};
    hao_swmd_provider_entry generic={100,normalized,&value,HAO_SWMD_GENERIC,2,1,0};
    hao_swmd_provider_map map={0,&generic,1};
    __atomic_store_n(&provider.head,&map,__ATOMIC_RELEASE);
    assert(hao_swmd_provider_find(&provider,HAO_SWMD_GENERIC,100,0,args)==&value);
    args[1]=(uintptr_t)witness_b;
    assert(hao_swmd_provider_find(&provider,HAO_SWMD_GENERIC,100,0,args)==&value);
    args[1]=(uintptr_t)witness_other;
    assert(!hao_swmd_provider_find(&provider,HAO_SWMD_GENERIC,100,0,args));
    args[1]=0;
    assert(!hao_swmd_provider_find(&provider,HAO_SWMD_GENERIC,100,0,args));
    assert(!hao_swmd_provider_find(&provider,HAO_SWMD_AUXILIARY,100,2,normalized));
    assert(!hao_swmd_provider_find(&provider,HAO_SWMD_GENERIC,101,0,args));
    provider.version++;
    assert(!hao_swmd_provider_find(&provider,HAO_SWMD_GENERIC,100,0,args));
    provider.version--;
    /* Headers: version 1 (24 bytes, the caches built before regions) and
     * version 2 (40 bytes) only; a version 2 header's region fields agree. */
    args[1]=(uintptr_t)witness_a;
    provider.version=1;provider.size=HAO_SWMD_PROVIDER_V1_SIZE;
    assert(hao_swmd_provider_valid(&provider) && hao_swmd_provider_find(&provider,HAO_SWMD_GENERIC,100,0,args)==&value);
    provider.size=sizeof provider;
    assert(!hao_swmd_provider_valid(&provider) && !hao_swmd_provider_find(&provider,HAO_SWMD_GENERIC,100,0,args));
    provider.version=2;provider.size=HAO_SWMD_PROVIDER_V1_SIZE;
    assert(!hao_swmd_provider_valid(&provider));
    provider.size=sizeof provider;
    assert(hao_swmd_provider_valid(&provider));
    const struct { uint64_t offset, size; int valid; } regions[]={
        {0x10000,4096,1},{0x10008,4096,0},{0x10000,0,0},{0,4096,0},{0x10000,HAO_SWMD_REGION_MAX,1},
        {0x10000,(uint64_t)HAO_SWMD_REGION_MAX+16,0}};
    for (unsigned i=0;i<sizeof regions/sizeof regions[0];i++) {
        provider.region_offset=regions[i].offset;provider.region_size=regions[i].size;
        assert(hao_swmd_provider_valid(&provider)==regions[i].valid);
    }
    provider.region_offset=provider.region_size=0;
    __atomic_store_n(&provider.head,0,__ATOMIC_RELEASE);
    pthread_t threads[4];
    for (unsigned i=0;i<4;i++)assert(!pthread_create(&threads[i],0,reader,0));
    for (unsigned i=0;i<128;i++) {
        entries[i]=(hao_swmd_provider_entry){i+1,&pending_arguments[i],NULL,HAO_SWMD_AUXILIARY,1,1,0};
        maps[i]=(hao_swmd_provider_map){__atomic_load_n(&provider.head,__ATOMIC_ACQUIRE),&entries[i],1};
        __atomic_store_n(&provider.head,&maps[i],__ATOMIC_RELEASE);
        /* Readers must not inspect these keys until value publishes them. */
        pending_arguments[i]=argument;
        __atomic_store_n(&entries[i].value,&value,__ATOMIC_RELEASE);
    }
    __atomic_store_n(&done,1,__ATOMIC_RELEASE);
    for (unsigned i=0;i<4;i++)assert(!pthread_join(threads[i],0));
    for (unsigned i=0;i<128;i++)assert(hao_swmd_provider_find(&provider,HAO_SWMD_AUXILIARY,i+1,1,&argument)==&value);
    puts("PASS: provider header v1/v2, metadata key equivalence, family separation and concurrent map publication and deferred activation");
    return 0;
}
