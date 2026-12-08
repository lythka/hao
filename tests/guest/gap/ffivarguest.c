// libffi calls a guest variadic function: a cif from ffi_prep_cif_var and
// ffi_call with a guest target (CPython's ctypes does this for
// PyBytes_FromFormat and every C function given more arguments than its
// argtypes). arm64 passes the variadic arguments on the stack. hao's libffi
// bridge has a guest entry only for fixed-argument interfaces and stops the
// process ("libffi: no exact guest call entry").
// build: -lffi
#include <ffi/ffi.h>
#include <stdarg.h>
#include <stdio.h>
static long vsum(int n, ...) {
    va_list ap;
    va_start(ap, n);
    long s = 0;
    for (int i = 0; i < n; i++) s = s * 10 + va_arg(ap, int);
    va_end(ap);
    return s;
}
int main(void) {
    ffi_cif cif;
    ffi_type *types[] = {&ffi_type_sint, &ffi_type_sint, &ffi_type_sint, &ffi_type_sint};
    if (ffi_prep_cif_var(&cif, FFI_DEFAULT_ABI, 1, 4, &ffi_type_slong, types) != FFI_OK) return 1;
    int n = 3, a = 4, b = 5, c = 6;
    void *args[] = {&n, &a, &b, &c};
    long r = 0;
    printf("prepared\n");
    fflush(stdout);
    ffi_call(&cif, FFI_FN(vsum), &r, args);
    printf("vsum %ld\n", r);
    return 0;
}
