/* Known amounts of each crossing hao_perf counts (tests/guest/perfcount.sh):
 * per round 2000 native calls (strlen), 2000 messages to a native method
 * ([NSString length]), one qsort whose comparator is a guest function
 * (native -> guest callbacks through a thunk) and 4000 CRC32 instructions
 * (an interpreter helper in translated code), and 50 calls from native code
 * to a guest function through a masked pointer (NX-fault callbacks;
 * perfcounthelper.c). With a second argument each
 * round prints "round N" and sleeps a second, so a snapshot can be taken
 * between rounds. */
#import <Foundation/Foundation.h>
#include <arm_acle.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

static int compares;
static int cmp(const void *a, const void *b)
{
    compares++;
    int x = *(const int *)a, y = *(const int *)b;
    return (x > y) - (x < y);
}

int perf_call_masked(uint64_t masked, uint64_t key, int n);
static int twice(int i) { return 2 * i; }

static const char *volatile names[4] = {"translated", "native", "callback", "helper"};

int main(int argc, char **argv)
{
    int rounds = argc > 1 ? atoi(argv[1]) : 1;
    bool pause = argc > 2;
    size_t total = 0;
    uint32_t crc = 0;
    NSString *s = [NSString stringWithFormat:@"hao perf %d", rounds];
    for (int r = 0; r < rounds; r++) {
        for (int i = 0; i < 2000; i++) total += strlen(names[i & 3]);
        for (int i = 0; i < 2000; i++) total += [s length];
        int v[64];
        for (int i = 0; i < 64; i++) v[i] = (i * 37) % 64;
        qsort(v, 64, sizeof v[0], cmp);
        total += (size_t)v[63];
        for (uint32_t i = 0; i < 4000; i++) crc = __crc32w(crc, i);
        const uint64_t key = 0x5a5a5a5a5a5a5a5aull;
        total += (size_t)perf_call_masked((uint64_t)(uintptr_t)twice ^ key, key, 50);
        if (pause) {
            printf("round %d\n", r);
            fflush(stdout);
            sleep(1);
        }
    }
    printf("total=%zu crc=%08x compares>=64: %d\n", total, crc, compares >= 64);
    return 0;
}
