// Exercise trackArgIndexOfMemInst on IR owned by the compiler's own LLVM.
// Usage: semantic /path/to/3802/libLLVM.dylib /path/to/libIGIL-Metal.dylib
#include <dlfcn.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

typedef void *Ref;
#define LLVM_APIS(X) \
 X(Ref, ContextCreate, (void)) \
 X(void, ContextDispose, (Ref)) \
 X(Ref, CreateMemoryBufferWithMemoryRangeCopy, (const char *, size_t, const char *)) \
 X(int, ParseIRInContext, (Ref, Ref, Ref *, char **)) \
 X(void, DisposeModule, (Ref)) \
 X(void, DisposeMessage, (char *)) \
 X(Ref, GetNamedFunction, (Ref, const char *)) \
 X(Ref, GetFirstBasicBlock, (Ref)) \
 X(Ref, GetNextBasicBlock, (Ref)) \
 X(Ref, GetFirstInstruction, (Ref)) \
 X(Ref, GetNextInstruction, (Ref)) \
 X(const char *, GetValueName, (Ref)) \
 X(Ref, GetParam, (Ref, unsigned)) \
 X(Ref, IsAStoreInst, (Ref)) \
 X(Ref, GetOperand, (Ref, unsigned)) \
 X(void, SetOperand, (Ref, unsigned, Ref)) \
 X(Ref, GetUndef, (Ref)) \
 X(Ref, TypeOf, (Ref)) \
 X(Ref, GetFirstUse, (Ref)) \
 X(Ref, GetUser, (Ref))
#define DECLARE(ret, name, args) static ret (*L##name) args;
LLVM_APIS(DECLARE)
#undef DECLARE

typedef int (*Track)(Ref, Ref, Ref *);
static const char track_symbol[] =
    "_ZN19IGILHelperFunctions22trackArgIndexOfMemInstERN4llvm8FunctionEPNS0_5ValueERPNS0_8ArgumentE";

struct Case {
    const char *name, *ir, *target;
    int expected;
    // Reattach this operand last to put its use at the front of its value's
    // use list. This makes the edge-order cases independent of parser order.
    const char *first_user;
    unsigned first_operand;
};

static const char store_order_ir[] =
    "define void @f(i8* %p) {\n"
    "  %q = bitcast i8* %p to i8**\n"
    "  store i8* %p, i8** %q\n"
    "  ret void\n}\n";
static const char gep_order_ir[] =
    "define i8 @f(i8* %p) {\n"
    "  %idx = ptrtoint i8* %p to i64\n"
    "  %q = getelementptr i8, i8* %p, i64 %idx\n"
    "  %target = load i8, i8* %q\n"
    "  ret i8 %target\n}\n";

#define CASE(name, ir, target, expected) {name, ir, target, expected, NULL, 0}
static const struct Case cases[] = {
    CASE("load pointer argument",
        "define i32 @f(i32* %p) { %target = load i32, i32* %p\n ret i32 %target }\n",
        "target", 0),
    CASE("index counts nonpointer parameters",
        "define i32 @f(i32 %x, float %y, i32* %p) {\n"
        " %target = load i32, i32* %p\n ret i32 %target }\n",
        "target", 2),
    CASE("unused pointer argument is skipped",
        "define i32 @f(i32* %unused, i32* %p) {\n"
        " %target = load i32, i32* %p\n ret i32 %target }\n",
        "target", 1),
    CASE("store uses pointer rather than stored value",
        "define void @f(i32* %value, i32** %destination) {\n"
        " store i32* %value, i32** %destination\n ret void }\n",
        "$store", 1),
    CASE("no pointer roots",
        "define i32 @f() { %target = load i32, i32* null\n ret i32 %target }\n",
        "target", -1),
    CASE("intermediate load is a traversal barrier",
        "define i32 @f(i32** %p) {\n"
        " %q = load i32*, i32** %p\n %target = load i32, i32* %q\n"
        " ret i32 %target }\n",
        "target", -1),
    CASE("GEP follows its base",
        "define i32 @f(i32* %p, i64 %index) {\n"
        " %q = getelementptr i32, i32* %p, i64 %index\n"
        " %target = load i32, i32* %q\n ret i32 %target }\n",
        "target", 0),
    CASE("intermediate GEP rejects its index ancestry",
        "define i32 @f(i8* %index_source, i32* %base) {\n"
        " %index = ptrtoint i8* %index_source to i64\n"
        " %q = getelementptr i32, i32* %base, i64 %index\n"
        " %target = load i32, i32* %q\n ret i32 %target }\n",
        "target", 1),
    CASE("target GEP accepts its index ancestry",
        "define i32* @f(i8* %index_source, i32* %base) {\n"
        " %index = ptrtoint i8* %index_source to i64\n"
        " %target = getelementptr i32, i32* %base, i64 %index\n"
        " ret i32* %target }\n",
        "target", 0),
    CASE("parameter order takes precedence over select operand order",
        "define i32 @f(i32* %first, i32* %second, i1 %condition) {\n"
        " %q = select i1 %condition, i32* %second, i32* %first\n"
        " %target = load i32, i32* %q\n ret i32 %target }\n",
        "target", 0),
    CASE("matching global takes precedence over parameter",
        "@g = global i32 0\n"
        "define i32 @f(i32* %p, i1 %condition) {\n"
        " %q = select i1 %condition, i32* %p, i32* @g\n"
        " %target = load i32, i32* %q\n ret i32 %target }\n",
        "target", -1),
    CASE("global behind intermediate load does not mask parameter",
        "@g = global i32* null\n"
        "define i32 @f(i32* %p, i1 %condition) {\n"
        " %global_value = load i32*, i32** @g\n"
        " %q = select i1 %condition, i32* %p, i32* %global_value\n"
        " %target = load i32, i32* %q\n ret i32 %target }\n",
        "target", 0),
    CASE("constant-expression GEP reaches global",
        "@g = global [4 x i32] zeroinitializer\n"
        "define i32 @f(i32* %unused) {\n"
        " %target = load i32, i32* getelementptr ([4 x i32], [4 x i32]* @g, i64 0, i64 2)\n"
        " ret i32 %target }\n",
        "target", -1),
    CASE("PHI cycle preserves reachable root",
        "define i32 @f(i32* %p, i1 %again) {\n"
        "entry: br label %loop\n"
        "loop: %q = phi i32* [ %p, %entry ], [ %next, %loop ]\n"
        " %target = load i32, i32* %q\n"
        " %next = getelementptr i32, i32* %q, i64 1\n"
        " br i1 %again, label %loop, label %exit\n"
        "exit: ret i32 %target\n}\n",
        "target", 0),
    CASE("unrelated PHI cycle terminates before next root",
        "define i32 @f(i32* %unrelated, i32* %p, i1 %again) {\n"
        "entry: br label %loop\n"
        "loop: %u = phi i32* [ %unrelated, %entry ], [ %unext, %loop ]\n"
        " %q = phi i32* [ %p, %entry ], [ %next, %loop ]\n"
        " %unext = getelementptr i32, i32* %u, i64 1\n"
        " %target = load i32, i32* %q\n"
        " %next = getelementptr i32, i32* %q, i64 1\n"
        " br i1 %again, label %loop, label %exit\n"
        "exit: ret i32 %target\n}\n",
        "target", 1),
    CASE("ordinary intermediate call is a traversal barrier",
        "declare i32* @identity(i32*)\n"
        "define i32 @f(i32* %p) {\n"
        " %q = call i32* @identity(i32* %p)\n"
        " %target = load i32, i32* %q\n ret i32 %target }\n",
        "target", -1),
    CASE("target ordinary call accepts argument ancestry",
        "declare i32* @identity(i32*)\n"
        "define i32* @f(i32* %p) {\n"
        " %target = call i32* @identity(i32* %p)\n ret i32* %target }\n",
        "target", 0),
    CASE("ordinary intrinsic call propagates ancestry",
        "declare i64 @llvm.ctpop.i64(i64)\n"
        "define i8 @f(i8* %p) {\n"
        " %bits = ptrtoint i8* %p to i64\n"
        " %count = call i64 @llvm.ctpop.i64(i64 %bits)\n"
        " %q = inttoptr i64 %count to i8*\n"
        " %target = load i8, i8* %q\n ret i8 %target }\n",
        "target", 0),
    CASE("IGIL load intrinsic is a traversal barrier",
        "declare i32* @llvm.igil.ld.test(i32*)\n"
        "define i32 @f(i32* %p) {\n"
        " %q = call i32* @llvm.igil.ld.test(i32* %p)\n"
        " %target = load i32, i32* %q\n ret i32 %target }\n",
        "target", -1),
    CASE("IGIL store intrinsic is a traversal barrier",
        "declare i32* @llvm.igil.st.test(i32*)\n"
        "define i32 @f(i32* %p) {\n"
        " %q = call i32* @llvm.igil.st.test(i32* %p)\n"
        " %target = load i32, i32* %q\n ret i32 %target }\n",
        "target", -1),
    {"store value edge visited before pointer path", store_order_ir, "$store", -1, "$store", 0},
    {"store pointer path visited before value edge", store_order_ir, "$store", 0, "q", 0},
    {"GEP index path visited before base edge", gep_order_ir, "target", -1, "idx", 0},
    {"GEP base edge visited before index path", gep_order_ir, "target", 0, "q", 0},
};
#undef CASE

static Ref instruction(Ref function, const char *name) {
    for (Ref block = LGetFirstBasicBlock(function); block; block = LGetNextBasicBlock(block))
        for (Ref value = LGetFirstInstruction(block); value; value = LGetNextInstruction(value))
            if ((!strcmp(name, "$store") && LIsAStoreInst(value)) ||
                !strcmp(name, LGetValueName(value))) return value;
    return NULL;
}

static int run_case(Track track, const struct Case *test) {
    Ref context = LContextCreate(), module = NULL;
    char *error = NULL;
    Ref buffer = LCreateMemoryBufferWithMemoryRangeCopy(test->ir, strlen(test->ir), test->name);
    if (LParseIRInContext(context, buffer, &module, &error)) {
        fprintf(stderr, "FAIL %s: parse: %s\n", test->name, error ? error : "unknown error");
        if (error) LDisposeMessage(error);
        LContextDispose(context);
        return 1;
    }
    Ref function = LGetNamedFunction(module, "f");
    Ref target = instruction(function, test->target);
    if (!target) {
        fprintf(stderr, "FAIL %s: target not found\n", test->name);
        LDisposeModule(module); LContextDispose(context);
        return 1;
    }
    if (test->first_user) {
        Ref user = instruction(function, test->first_user);
        if (!user) { fprintf(stderr, "missing edge-order instruction\n"); exit(2); }
        Ref value = LGetOperand(user, test->first_operand);
        LSetOperand(user, test->first_operand, LGetUndef(LTypeOf(value)));
        LSetOperand(user, test->first_operand, value);
        if (LGetUser(LGetFirstUse(value)) != user) {
            fprintf(stderr, "FAIL %s: failed to establish use-list order\n", test->name);
            LDisposeModule(module); LContextDispose(context);
            return 1;
        }
    }
    Ref expected_arg = test->expected < 0 ? NULL : LGetParam(function, (unsigned)test->expected);
    // A nonnull sentinel also verifies the helper clears the output on failure.
    Ref argument = function;
    int result = track(function, target, &argument);
    int failed = result != test->expected || argument != expected_arg;
    if (failed)
        fprintf(stderr, "FAIL %s: index=%d arg=%p; expected index=%d arg=%p\n",
                test->name, result, argument, test->expected, expected_arg);
    else
        printf("PASS %s: index=%d\n", test->name, result);
    LDisposeModule(module);
    LContextDispose(context);
    return failed;
}

int main(int argc, char **argv) {
    if (argc != 3) {
        fprintf(stderr, "usage: %s LLVM.dylib libIGIL-Metal.dylib\n", argv[0]);
        return 2;
    }
    void *llvm = dlopen(argv[1], RTLD_NOW | RTLD_LOCAL);
    if (!llvm) { fprintf(stderr, "LLVM: %s\n", dlerror()); return 2; }
#define LOAD(ret, name, args) do { \
    L##name = (ret (*) args)dlsym(llvm, "LLVM" #name); \
    if (!L##name) { fprintf(stderr, "LLVM%s: %s\n", #name, dlerror()); return 2; } \
} while (0);
    LLVM_APIS(LOAD)
#undef LOAD
    void *igil = dlopen(argv[2], RTLD_NOW | RTLD_LOCAL);
    if (!igil) { fprintf(stderr, "IGIL: %s\n", dlerror()); return 2; }
    Track track = (Track)dlsym(igil, track_symbol);
    if (!track) { fprintf(stderr, "trackArg: %s\n", dlerror()); return 2; }
    unsigned failures = 0;
    for (size_t i = 0; i < sizeof cases / sizeof *cases; ++i)
        failures += (unsigned)run_case(track, &cases[i]);
    printf("%zu cases, %u failures\n", sizeof cases / sizeof *cases, failures);
    return failures ? 1 : 0;
}
