#include <stdio.h>
#include <stdint.h>
#include <ptrauth.h>
extern void *signed_address(void);
__attribute__((noinline)) long ordinary_c(long x) { return x + 7; }
int main(void) {
    void *a = signed_address();
    void *b = ptrauth_strip((void *)ordinary_c, ptrauth_key_function_pointer);
    printf("pac identity %d\n", a == b);
    return a != b;
}
