/* tests/guest/strict.sh: one kind of report hao continues past per mode, and none in "clean".
 *   clean    no native call at all: its line goes out through the write system call (hao/syscall.c), so no
 *            route is bound, whatever interface units the host has
 *   unknown  sk_twice (strict_lib.c): no description, its route inferred from guest code (UNKNOWN)
 *   mask     sk_apply with a guest callback: under HAO_BRIDGE_CHECK=1 with the unit strict.sh writes, whose
 *            mask leaves the callback slot out, a mismatch */
#include <stdio.h>

int sk_twice(int v);
int sk_apply(int (*f)(int), int v);

static int thrice(int v) { return 3 * v; }

static void say(const char *b, unsigned long n)
{
    register long x0 __asm__("x0") = 1;
    register const char *x1 __asm__("x1") = b;
    register unsigned long x2 __asm__("x2") = n;
    register long x16 __asm__("x16") = 4;   /* SYS_write */
    __asm__ volatile("svc #0x80" : "+r"(x0) : "r"(x1), "r"(x2), "r"(x16) : "memory", "cc");
}

int main(int argc, char **argv)
{
    char m = argc > 1 ? argv[1][0] : 'c';
    if (m == 'u') printf("unknown: %d\n", sk_twice(21));
    else if (m == 'm') printf("mask: %d\n", sk_apply(thrice, 14));
    else say("clean\n", 6);
    return 0;
}
