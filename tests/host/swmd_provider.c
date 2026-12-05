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
    puts("PASS: metadata key equivalence, family separation and concurrent map publication and deferred activation");
    return 0;
}
