/* A guest C function returning a struct in memory (arm64: its buffer in x8), called by C-convention native
 * code in an image with Swift metadata that leaves a data pointer in rax (tests/guest/x8sret.sh,
 * x8sretcall.S). The guest's own code takes x8 as an input and the caller's image has Swift metadata, so
 * hao passes rax as x8 (runtime.c hao_callback): the result overwrites the words rax points to (here a
 * canary) and the caller's buffer (rdi on x86_64) stays unwritten. The convention is the caller's, not its
 * image's: equal output to native arm64 needs evidence that the caller is Swift. */
#include <stdio.h>
#include <stdlib.h>
struct l3 { long a, b, c; };
long x8sret_call(struct l3 (*f)(long), long k, void *stale);
__attribute__((noinline)) static struct l3 make(long k) { struct l3 r = {k, k + 1, k + 2}; return r; }

int main(void)
{
    long *canary = calloc(4, sizeof *canary);
    for (int i = 0; i < 4; i++) canary[i] = 0x5a5a;
    long sum = x8sret_call(make, 10, canary);
    printf("C caller, Swift image: sum %ld\n", sum);
    printf("stale rax words: %#lx %#lx %#lx %#lx\n", canary[0], canary[1], canary[2], canary[3]);
    free(canary);
    return 0;
}
