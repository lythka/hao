.text
.globl _signed_address
.p2align 2
_signed_address:
    adrp x0, _ordinary_c@PAGE
    add x0, x0, _ordinary_c@PAGEOFF
    mov x17, #1234
    pacia x0, x17
    xpaci x0
    ret
