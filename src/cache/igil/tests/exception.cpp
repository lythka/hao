// Inject a C++ allocation exception inside original isValueUsed, then require
// it to cross the original cleanup and every added wrapper frame unchanged.
// Usage: exception /path/to/3802/libLLVM.dylib /path/to/libIGIL-Metal.dylib
#include <atomic>
#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <cstdint>
#include <dlfcn.h>
#include <mach-o/loader.h>
#include <new>

struct Injected {};

// Compile this source once with EXCEPTION_INTERPOSER as a dylib and once as
// the driver linked to it. dyld registers interpose sections only in dylibs.
#if EXCEPTION_INTERPOSER
static std::atomic<bool> armed{false};
static void *injection_caller;
static std::uintptr_t watch_begin, watch_end;
static void *allocations[64];
static unsigned allocation_count;
static bool allocation_overflow;
extern "C" void exception_test_arm(bool value) { armed.store(value, std::memory_order_relaxed); }
extern "C" void *exception_test_caller(void) { return injection_caller; }
extern "C" void exception_test_watch(std::uintptr_t begin, std::uintptr_t end) {
    watch_begin = begin; watch_end = end;
    allocation_count = 0; allocation_overflow = false;
    for (void *&p : allocations) p = nullptr;
}
extern "C" unsigned exception_test_allocations(void) { return allocation_count; }
extern "C" int exception_test_outstanding(void) {
    watch_begin = watch_end = 0;
    if (allocation_overflow) return -1;
    int count = 0;
    for (void *p : allocations) count += p != nullptr;
    return count;
}

extern "C" __attribute__((noinline, optnone)) void *exception_test_malloc(std::size_t size) {
    void *p = std::malloc(size);
    auto caller = reinterpret_cast<std::uintptr_t>(__builtin_return_address(0));
    if (p && watch_begin && caller >= watch_begin && caller < watch_end) {
        ++allocation_count;
        for (void *&slot : allocations)
            if (!slot) { slot = p; return p; }
        allocation_overflow = true;
    }
    return p;
}
extern "C" void exception_test_free(void *p) {
    if (p && watch_begin)
        for (void *&slot : allocations)
            if (slot == p) { slot = nullptr; break; }
    std::free(p);
}

extern "C" __attribute__((noinline, optnone)) void *exception_test_new(std::size_t size) {
    if (armed.exchange(false, std::memory_order_relaxed)) {
        injection_caller = __builtin_return_address(0);
        throw Injected{};
    }
    if (void *p = std::malloc(size ? size : 1)) return p;
    throw std::bad_alloc{};
}

struct Interpose { const void *replacement, *original; };
__attribute__((used, section("__DATA,__interpose")))
static const Interpose interpose_new = {
    reinterpret_cast<const void *>(&exception_test_new),
    reinterpret_cast<const void *>(static_cast<void *(*)(std::size_t)>(&::operator new))
};
__attribute__((used, section("__DATA,__interpose")))
static const Interpose interpose_malloc = {
    reinterpret_cast<const void *>(&exception_test_malloc),
    reinterpret_cast<const void *>(&std::malloc)
};
__attribute__((used, section("__DATA,__interpose")))
static const Interpose interpose_free = {
    reinterpret_cast<const void *>(&exception_test_free),
    reinterpret_cast<const void *>(&std::free)
};

#else
extern "C" void exception_test_arm(bool);
extern "C" void *exception_test_caller(void);
extern "C" void exception_test_watch(std::uintptr_t, std::uintptr_t);
extern "C" unsigned exception_test_allocations(void);
extern "C" int exception_test_outstanding(void);

using Ref = void *;
template<class T> static T symbol(void *library, const char *name) {
    void *p = dlsym(library, name);
    if (!p) { std::fprintf(stderr, "%s: %s\n", name, dlerror()); std::exit(2); }
    return reinterpret_cast<T>(p);
}

int main(int argc, char **argv) {
    if (argc != 3) {
        std::fprintf(stderr, "usage: %s LLVM.dylib libIGIL-Metal.dylib\n", argv[0]);
        return 2;
    }
    void *llvm = dlopen(argv[1], RTLD_NOW | RTLD_LOCAL);
    if (!llvm) { std::fprintf(stderr, "LLVM: %s\n", dlerror()); return 2; }
    void *igil = dlopen(argv[2], RTLD_NOW | RTLD_LOCAL);
    if (!igil) { std::fprintf(stderr, "IGIL: %s\n", dlerror()); return 2; }

    auto context_create = symbol<Ref (*)()>(llvm, "LLVMContextCreate");
    auto context_dispose = symbol<void (*)(Ref)>(llvm, "LLVMContextDispose");
    auto buffer_create = symbol<Ref (*)(const char *, std::size_t, const char *)>(llvm,
        "LLVMCreateMemoryBufferWithMemoryRangeCopy");
    auto parse = symbol<int (*)(Ref, Ref, Ref *, char **)>(llvm, "LLVMParseIRInContext");
    auto dispose = symbol<void (*)(Ref)>(llvm, "LLVMDisposeModule");
    auto get_function = symbol<Ref (*)(Ref, const char *)>(llvm, "LLVMGetNamedFunction");
    auto get_block = symbol<Ref (*)(Ref)>(llvm, "LLVMGetFirstBasicBlock");
    auto get_instruction = symbol<Ref (*)(Ref)>(llvm, "LLVMGetFirstInstruction");
    auto next_instruction = symbol<Ref (*)(Ref)>(llvm, "LLVMGetNextInstruction");
    auto get_parameter = symbol<Ref (*)(Ref, unsigned)>(llvm, "LLVMGetParam");
    auto track = symbol<int (*)(Ref, Ref, Ref *)>(igil,
        "_ZN19IGILHelperFunctions22trackArgIndexOfMemInstERN4llvm8FunctionEPNS0_5ValueERPNS0_8ArgumentE");

    const char ir[] =
        "define i32 @f(i8* %p) {\n"
        " %q = bitcast i8* %p to i32*\n"
        " %target = load i32, i32* %q\n"
        " ret i32 %target\n}\n";
    Ref context = context_create(), module = nullptr;
    char *error = nullptr;
    if (parse(context, buffer_create(ir, std::strlen(ir), "exception-test"), &module, &error)) {
        std::fprintf(stderr, "parse: %s\n", error ? error : "unknown error");
        return 2;
    }
    Ref function = get_function(module, "f");
    Ref target = next_instruction(get_instruction(get_block(function)));
    Ref parameter = get_parameter(function, 0); // Materialize before arming.
    Ref argument = nullptr;

    // Initialize any long-lived API table before watching per-query storage.
    if (track(function, target, &argument) != 0 || argument != parameter) {
        std::fprintf(stderr, "FAIL: warm-up query returned the wrong argument\n");
        return 1;
    }
    Dl_info image{};
    if (!dladdr(reinterpret_cast<void *>(track), &image)) return 2;
    auto header = static_cast<const mach_header_64 *>(image.dli_fbase);
    auto cursor = reinterpret_cast<const unsigned char *>(header + 1);
    std::uintptr_t image_vm = 0, patch_vm = 0, patch_size = 0;
    for (unsigned i = 0; i < header->ncmds; ++i) {
        auto command = reinterpret_cast<const load_command *>(cursor);
        if (command->cmd == LC_SEGMENT_64) {
            auto segment = reinterpret_cast<const segment_command_64 *>(cursor);
            if (!std::strcmp(segment->segname, "__TEXT")) image_vm = segment->vmaddr;
            if (!std::strcmp(segment->segname, "__PATCH")) {
                patch_vm = segment->vmaddr; patch_size = segment->vmsize;
            }
        }
        cursor += command->cmdsize;
    }
    if (patch_vm) {
        auto begin = reinterpret_cast<std::uintptr_t>(header) + patch_vm - image_vm;
        exception_test_watch(begin, begin + patch_size);
    }

    bool caught = false;
    exception_test_arm(true);
    try {
        (void)track(function, target, &argument);
    } catch (const Injected &) {
        caught = true;
    } catch (...) {
        exception_test_arm(false);
        std::fprintf(stderr, "FAIL: exception changed type\n");
        return 1;
    }
    exception_test_arm(false);
    unsigned observed_allocations = exception_test_allocations();
    int outstanding = exception_test_outstanding();
    void *injection_caller = exception_test_caller();
    Dl_info caller{};
    if (!caught || !injection_caller || !dladdr(injection_caller, &caller) ||
        !caller.dli_fname || !std::strstr(caller.dli_fname, "libIGIL-Metal")) {
        std::fprintf(stderr, "FAIL: injected exception was not caught from IGIL (caught=%d, caller=%p, image=%s, symbol=%s)\n",
                     caught, injection_caller, caller.dli_fname ? caller.dli_fname : "?",
                     caller.dli_sname ? caller.dli_sname : "?");
        return 1;
    }
    std::printf("PASS exception propagated unchanged from %s (%s)\n",
                caller.dli_fname, caller.dli_sname ? caller.dli_sname : "unnamed symbol");
    if (outstanding || (patch_vm && !observed_allocations)) {
        std::fprintf(stderr, "FAIL: patch allocations=%u outstanding=%d\n",
                     observed_allocations, outstanding);
        return 1;
    }
    std::printf("PASS exception cleanup: patch allocations=%u outstanding=%d\n",
                observed_allocations, outstanding);
    argument = nullptr;
    int index = track(function, target, &argument);
    if (index != 0 || argument != parameter) {
        std::fprintf(stderr, "FAIL: subsequent query returned index=%d arg=%p expected=%p\n",
                     index, argument, parameter);
        return 1;
    }
    std::puts("PASS subsequent ordinary query returned argument 0");
    dispose(module);
    context_dispose(context);
    return 0;
}
#endif
