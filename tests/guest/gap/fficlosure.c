// libffi closures through the system libffi: ffi_closure_alloc of any size
// (arm64 libffi allocates what it is asked for; CPython's _ctypes asks for
// sizeof(void *) at import and treats NULL as MemoryError), then a full
// closure prepared, called through its code address and freed.
// build: -lffi
#include <ffi/ffi.h>
#include <stdio.h>
static void add(ffi_cif *cif, void *ret, void **args, void *data) {
    (void)cif;
    *(ffi_arg *)ret = *(int *)args[0] + *(int *)args[1] + *(int *)data;
}
int main(void) {
    for (size_t n = 1; n <= sizeof(ffi_closure) + 8; n += 7) {
        void *code = NULL;
        void *p = ffi_closure_alloc(n, &code);
        printf("alloc %zu: %s, code %s\n", n, p ? "ok" : "NULL", code ? "set" : "unset");
        if (p) ffi_closure_free(p);
    }
    ffi_cif cif;
    ffi_type *args[2] = {&ffi_type_sint, &ffi_type_sint};
    if (ffi_prep_cif(&cif, FFI_DEFAULT_ABI, 2, &ffi_type_sint, args) != FFI_OK) return 1;
    void *code = NULL;
    ffi_closure *c = ffi_closure_alloc(sizeof *c, &code);
    static int bias = 100;
    if (!c || ffi_prep_closure_loc(c, &cif, add, &bias, code) != FFI_OK) return 2;
    int (*fn)(int, int) = (int (*)(int, int))code;
    printf("closure: %d %d\n", fn(1, 2), fn(-50, 7));
    ffi_closure_free(c);
    return 0;
}
