/* Native C-convention caller of tests/guest/x8sret.sh in an image with Swift metadata (a __swift5_types
 * section, as Swift frameworks have): x8sret_call(f, k, stale) calls f(k), a function returning a
 * three-word struct in memory, by the C convention (x86_64: the result's buffer in rdi, k in rsi; arm64:
 * the buffer in x8, k in x0), with STALE left in rax as a C caller leaves any value there (arm64: x8 holds
 * the buffer, so STALE is unused). It returns the sum of the three result words. */
    .section __TEXT,__swift5_types
    .p2align 2
    .long 0
    .text
    .globl _x8sret_call
#if defined(__x86_64__)
    .p2align 4
_x8sret_call:
    pushq %rbp
    movq %rsp, %rbp
    subq $32, %rsp
    movq $0, -32(%rbp)
    movq $0, -24(%rbp)
    movq $0, -16(%rbp)
    movq %rdi, %r11
    leaq -32(%rbp), %rdi
    movq %rdx, %rax
    callq *%r11
    movq -32(%rbp), %rax
    addq -24(%rbp), %rax
    addq -16(%rbp), %rax
    movq %rbp, %rsp
    popq %rbp
    retq
#elif defined(__arm64__)
#if __has_feature(ptrauth_calls)
#define CALL blraaz x16
#else
#define CALL blr x16
#endif
    .p2align 2
_x8sret_call:
    stp x29, x30, [sp, #-48]!
    mov x29, sp
    stp xzr, xzr, [sp, #16]
    str xzr, [sp, #32]
    mov x16, x0
    mov x0, x1
    add x8, sp, #16
    CALL
    ldp x9, x10, [sp, #16]
    ldr x11, [sp, #32]
    add x0, x9, x10
    add x0, x0, x11
    ldp x29, x30, [sp], #48
    ret
#endif
