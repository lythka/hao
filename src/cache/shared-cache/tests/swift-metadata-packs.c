// Fixture for the witness runtime's pack-keyed lookups (test_witness_runtime.py, MetadataPacks), linked to the
// witness runtime object: hao_metadata_lookup with a generic struct descriptor whose one key parameter is a type pack
// (GenericPackShapeHeader after the requirements). The tables hold a record under the static pack of its elements;
// a caller hands in its own pack (another pointer, as Swift's interned or a stack pack is). One JSON line on stdout;
// exit 0 only when every assertion holds.
#include "swift-witness-runtime.h"
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#define CHECK(c) do { if (!(c)) { printf("{\"failed\":\"%s\",\"line\":%d}\n", #c, __LINE__); exit(1); } } while (0)

static const uint32_t mode = 2;
static uintptr_t element_x, element_y, element_z;   // stand-ins for element metadata (only their addresses count)
static uintptr_t record, plain_record;
// Static packs as the producer lays them out: the count, then the elements; the pointer is the first element's
// address tagged 1. Sorted by (count, elements).
static uintptr_t pack_one[2], pack_two[3];
static uintptr_t packs[2];
// A generic struct (kind 17, generic flag 0x80) with one type-pack parameter: the header's params, requirements,
// key arguments (one shape length + the pack) and flags (1: type packs); the parameter byte 0x81 (key, pack); the
// shape header (one pack, one shape class) and its descriptor (metadata pack at key argument 1, shape class 0).
static uint32_t descriptor[16], plain_descriptor[16];
static unsigned original_calls, original_raw_calls;
static const void *last_pack;

static const void *original(const void *d, const void *const *arguments) {
    original_calls++;
    if (d == plain_descriptor) { original_raw_calls++; return arguments[0] == &element_x ? &plain_record : 0; }
    last_pack = arguments[1];
    return arguments[0] == (const void *)2 && arguments[1] == (const void *)packs[1] ? &record : 0;
}

int main(void) {
    descriptor[0] = 0x80 | 17;
    uint16_t *g = (uint16_t *)(descriptor + 9);
    g[0] = 1; g[1] = 0; g[2] = 2; g[3] = 1;
    ((unsigned char *)(descriptor + 11))[0] = 0x81;
    uint16_t *h = (uint16_t *)(descriptor + 12);
    h[0] = 1; h[1] = 1;
    h[2] = 0; h[3] = 1; h[4] = 0; h[5] = 0;
    plain_descriptor[0] = 0x80 | 17;
    g = (uint16_t *)(plain_descriptor + 9);
    g[0] = 1; g[1] = 0; g[2] = 1; g[3] = 0;
    ((unsigned char *)(plain_descriptor + 11))[0] = 0x80;

    uintptr_t a = (uintptr_t)&element_x, b = (uintptr_t)&element_y;
    uintptr_t low = a < b ? a : b, high = a < b ? b : a;
    pack_one[0] = 1; pack_one[1] = low;
    pack_two[0] = 2; pack_two[1] = low; pack_two[2] = high;
    packs[0] = (uintptr_t)(pack_one + 1) | 1;
    packs[1] = (uintptr_t)(pack_two + 1) | 1;
    hao_metadata_runtime = (struct MetadataRuntime){&mode, 0, 0, original, 0, 0, {0}, packs, 2};

    // A caller's pack (on its stack, untagged) with the static pack's elements finds the record through it.
    uintptr_t stack_pack[3] = {2, low, high};
    const void *key[2] = {(const void *)2, stack_pack + 1};
    CHECK(hao_metadata_lookup(descriptor, key) == &record);
    CHECK(last_pack == (const void *)packs[1]);
    // Swift's interned form (tagged on heap) as well.
    const void *tagged[2] = {(const void *)2, (const void *)((uintptr_t)(stack_pack + 1) | 1)};
    CHECK(hao_metadata_lookup(descriptor, tagged) == &record);
    // Elements no static pack has: no record (the original lookup only ever saw the caller's own pack).
    uintptr_t other[3] = {2, low, (uintptr_t)&element_z};
    const void *missing[2] = {(const void *)2, other + 1};
    unsigned before = original_calls;
    CHECK(hao_metadata_lookup(descriptor, missing) == 0);
    CHECK(original_calls == before + 1 && last_pack == other + 1);
    // Shape length 1 over the same storage is the one-element pack: its static pack is the one looked up.
    const void *shorter[2] = {(const void *)1, stack_pack + 1};
    CHECK(hao_metadata_lookup(descriptor, shorter) == 0 && last_pack == (const void *)packs[0]);
    // Only a longer static pack with the same leading elements: not this key's (counts differ), so the original
    // lookup only ever sees the caller's own pack.
    static uintptr_t pack_three[4];
    pack_three[0] = 3; pack_three[1] = low; pack_three[2] = high; pack_three[3] = (uintptr_t)&element_z;
    uintptr_t longer[1] = {(uintptr_t)(pack_three + 1) | 1};
    hao_metadata_runtime.packs = longer; hao_metadata_runtime.pack_count = 1;
    CHECK(hao_metadata_lookup(descriptor, key) == 0 && last_pack == stack_pack + 1);
    hao_metadata_runtime.packs = packs; hao_metadata_runtime.pack_count = 2;
    // A descriptor without packs: one lookup with the caller's own words, as before.
    const void *plain[1] = {&element_x};
    CHECK(hao_metadata_lookup(plain_descriptor, plain) == &plain_record && original_raw_calls == 1);
    printf("{\"packs\":true,\"original_calls\":%u}\n", original_calls);
    return 0;
}
