/* fuzz.c SECONDS FILE...: the worker's two readers, decode (the split runtime) and repair (the compiler), on mutations
 * of FILE... for SECONDS, under the address and undefined-behaviour sanitizers (tests/fuzz.sh builds it). Neither may
 * read or write outside its input. */
#define main worker_main
#include "../quad_runtime.c"
#undef main
#include <time.h>

int main(int argc, char **argv) {
    uint64_t x = 0x9e3779b97f4a7c15ull, runs = 0;
    uint8_t *seeds[16];
    size_t sizes[16];
    for (int f = 2; f < argc && f < 18; f++)
        if (!(seeds[f - 2] = slurp(argv[f], &sizes[f - 2]))) return 2;
    time_t until = time(NULL) + atoi(argv[1]);
    while (time(NULL) < until)
        for (int f = 0; f < argc - 2 && f < 16; f++, runs++) {
            size_t n = sizes[f];
            const uint8_t *seed = seeds[f];
            x ^= x << 13, x ^= x >> 7, x ^= x << 17;
            size_t len = n ? (x >> 8) % (n + 1) : 0; /* a cut, sometimes the whole */
            if (x & 1) len = n;
            uint8_t *d = malloc(len ? len : 1);
            memcpy(d, seed, len);
            for (int k = (int)(x >> 40) % 9; k >= 0 && len; k--) { /* a few bytes set at random */
                x ^= x << 13, x ^= x >> 7, x ^= x << 17;
                d[(x >> 16) % len] = (uint8_t)(x >> 3);
            }
            size_t count;
            const char *why;
            free(decode(d, len, &count, &why));
            repair(d, len);
            free(d);
        }
    printf("%llu runs\n", (unsigned long long)runs);
    return 0;
}
