/*
 * fusedstub_rebind: rewrite the main image's own import slot for a symbol, as
 * fishhook-style interposers do (tests/guest/fusedstub.sh). Finds the slot
 * through the image's indirect symbol table: every section of type
 * S_NON_LAZY_SYMBOL_POINTERS or S_LAZY_SYMBOL_POINTERS (__got, __auth_got,
 * __la_symbol_ptr), entry k naming indirect symbol reserved1 + k. The slot's
 * page is made writable with VM_PROT_COPY first. The tests link with
 * -no_data_const, so the slots are in __DATA: hao maps a guest's __DATA_CONST
 * without write in its maximum protection. Returns the previous value, or 0
 * when the image imports no such symbol or the page stays read-only.
 */
#include <mach-o/loader.h>
#include <mach-o/nlist.h>
#include <mach/mach.h>
#include <stdint.h>
#include <string.h>

extern const struct mach_header_64 _mh_execute_header;

static void **slot_for(const char *name)
{
    const struct mach_header_64 *mh = &_mh_execute_header;
    const uint8_t *p = (const uint8_t *)(mh + 1);
    const struct segment_command_64 *text = 0, *linkedit = 0;
    const struct symtab_command *st = 0;
    const struct dysymtab_command *dst = 0;
    for (uint32_t k = 0; k < mh->ncmds; k++, p += ((const struct load_command *)p)->cmdsize) {
        const struct load_command *lc = (const void *)p;
        if (lc->cmd == LC_SEGMENT_64) {
            const struct segment_command_64 *sg = (const void *)p;
            if (!strcmp(sg->segname, "__TEXT")) text = sg;
            if (!strcmp(sg->segname, "__LINKEDIT")) linkedit = sg;
        } else if (lc->cmd == LC_SYMTAB) st = (const void *)p;
        else if (lc->cmd == LC_DYSYMTAB) dst = (const void *)p;
    }
    if (!text || !linkedit || !st || !dst) return 0;
    uintptr_t slide = (uintptr_t)mh - text->vmaddr;
    uintptr_t le = linkedit->vmaddr + slide - linkedit->fileoff;
    const struct nlist_64 *syms = (const void *)(le + st->symoff);
    const char *strs = (const char *)(le + st->stroff);
    const uint32_t *ind = (const uint32_t *)(le + dst->indirectsymoff);
    p = (const uint8_t *)(mh + 1);
    for (uint32_t k = 0; k < mh->ncmds; k++, p += ((const struct load_command *)p)->cmdsize) {
        const struct segment_command_64 *sg = (const void *)p;
        if (sg->cmd != LC_SEGMENT_64) continue;
        const struct section_64 *sc = (const void *)(sg + 1);
        for (uint32_t j = 0; j < sg->nsects; j++, sc++) {
            uint32_t type = sc->flags & SECTION_TYPE;
            if (type != S_NON_LAZY_SYMBOL_POINTERS && type != S_LAZY_SYMBOL_POINTERS) continue;
            void **slots = (void **)(sc->addr + slide);
            for (uint64_t i = 0; i < sc->size / 8; i++) {
                uint32_t s = ind[sc->reserved1 + i];
                if (s & (INDIRECT_SYMBOL_ABS | INDIRECT_SYMBOL_LOCAL)) continue;
                if (!strcmp(strs + syms[s].n_un.n_strx, name)) return &slots[i];
            }
        }
    }
    return 0;
}

void *fused_rebind(const char *name, void *to)
{
    void **slot = slot_for(name);
    if (!slot) return 0;
    vm_address_t page = (vm_address_t)slot & ~(vm_address_t)(vm_page_size - 1);
    if (vm_protect(mach_task_self(), page, vm_page_size, 0, VM_PROT_READ | VM_PROT_WRITE | VM_PROT_COPY) != KERN_SUCCESS)
        return 0;
    void *old = *slot;
    __atomic_store_n(slot, to, __ATOMIC_RELEASE);
    return old;
}

/* tests/guest/fusedswift.swift: swift_release's slot pointed at a guest hook that calls the original */
static void (*real_swift_release)(void *);
static long hook_calls;
static void hook_release(void *o)
{
    hook_calls++;
    real_swift_release(o);
}
int fused_hook_install(void)
{
    real_swift_release = (void (*)(void *))fused_rebind("_swift_release", (void *)hook_release);
    return real_swift_release != 0;
}
void fused_hook_remove(void) { fused_rebind("_swift_release", (void *)real_swift_release); }
long fused_hook_calls(void) { return hook_calls; }
