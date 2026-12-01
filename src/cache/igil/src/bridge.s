.text
.globl _igil_invoke
_igil_invoke:
    .cfi_startproc
    pushq %rbp
    .cfi_def_cfa_offset 16
    .cfi_offset %rbp, -16
    movq %rsp, %rbp
    .cfi_def_cfa_register %rbp
    subq $16, %rsp
    movq %rcx, -8(%rbp)
    callq _igil_original
    leave
    retq
    .cfi_endproc

/* Called only at the two patched call sites inside original trackArg.
 * Its rbp points to our caller's frame; that frame links to igil_invoke.
 * All five original isValueUsed arguments remain intact.
 */
.globl _igil_filter_entry
_igil_filter_entry:
    movq (%rbp), %r9
    movq -8(%r9), %r9
    jmp _igil_filter_used

/* The producer supplies the displaced prologue and relative continuation. */
.globl _igil_original
_igil_original:
    .cfi_startproc
    pushq %rbp
    .cfi_def_cfa_offset 16
    .cfi_offset %rbp, -16
    movq %rsp, %rbp
    .cfi_def_cfa_register %rbp
    pushq %r15
    .cfi_offset %r15, -24
    .space 5, 0x90
    .cfi_endproc
