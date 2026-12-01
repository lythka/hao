/* Replay one captured MTLCodeGenService request in an isolated process.
 * The Python runner owns the timeout, including synchronous compiler hangs.
 * Reply and error bytes are preserved separately; result.json contains numbers.
 */
#include <dispatch/dispatch.h>
#include <dlfcn.h>
#include <errno.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/resource.h>
#include <sys/stat.h>
#include <time.h>
#include <unistd.h>

typedef void *(*create_fn)(void);
typedef void (*set_plugin_fn)(void *, const char *, const void *, size_t);
typedef void (*build_fn)(void *, unsigned, unsigned, const void *, size_t,
                        void (^)(unsigned, const void *, size_t, const char *));

static void die(const char *operation, const char *path) {
    fprintf(stderr, "%s %s: %s\n", operation, path, strerror(errno));
    exit(2);
}

static void *read_file(const char *path, size_t *size) {
    FILE *file = fopen(path, "rb");
    if (!file) die("open", path);
    struct stat info;
    if (fstat(fileno(file), &info)) die("stat", path);
    *size = (size_t)info.st_size;
    void *data = malloc(*size ? *size : 1);
    if (!data) die("allocate", path);
    if (fread(data, 1, *size, file) != *size) die("read", path);
    if (fclose(file)) die("close", path);
    return data;
}

static void write_file(const char *path, const void *data, size_t size) {
    FILE *file = fopen(path, "wb");
    if (!file) die("open", path);
    if (size && fwrite(data, 1, size, file) != size) die("write", path);
    if (fclose(file)) die("close", path);
}

static unsigned number(const char *text) {
    char *end;
    errno = 0;
    unsigned long n = strtoul(text, &end, 10);
    if (errno || !*text || *end || n > 0xffffffffUL) {
        fprintf(stderr, "invalid unsigned value: %s\n", text);
        exit(2);
    }
    return (unsigned)n;
}

static double seconds(struct timeval value) {
    return value.tv_sec + value.tv_usec * 1e-6;
}

static double wall_now(void) {
    struct timespec t;
    clock_gettime(CLOCK_MONOTONIC, &t);
    return t.tv_sec + t.tv_nsec * 1e-9;
}

int main(int argc, char **argv) {
    if (argc != 7) {
        fprintf(stderr, "usage: raw-replay compiler plugin targetdata request type llvm\n");
        return 2;
    }
    unsigned type = number(argv[5]), llvm = number(argv[6]);
    size_t target_size, request_size;
    void *target = read_file(argv[3], &target_size);
    void *request = read_file(argv[4], &request_size);
    void *library = dlopen(argv[1], RTLD_NOW | RTLD_GLOBAL);
    if (!library) { fprintf(stderr, "compiler load: %s\n", dlerror()); return 3; }
    create_fn create = (create_fn)dlsym(library, "MTLCodeGenServiceCreate");
    set_plugin_fn set = (set_plugin_fn)dlsym(library, "MTLCodeGenServiceSetPluginPath");
    build_fn build = (build_fn)dlsym(library, "MTLCodeGenServiceBuildRequest");
    if (!create || !set || !build) { fprintf(stderr, "missing compiler export\n"); return 3; }
    void *service = create();
    if (!service) { fprintf(stderr, "compiler service creation failed\n"); return 3; }
    set(service, argv[2], target, target_size);
    dispatch_semaphore_t done = dispatch_semaphore_create(0);
    struct rusage before;
    getrusage(RUSAGE_SELF, &before);
    double start = wall_now();
    fprintf(stderr, "request type=%u llvm=%u bytes=%zu\n", type, llvm, request_size);
    fflush(stderr);
    build(service, type, llvm, request, request_size,
          ^(unsigned status, const void *reply, size_t length, const char *error) {
        struct rusage after;
        getrusage(RUSAGE_SELF, &after);
        double wall = wall_now() - start;
        size_t error_size = error ? strlen(error) : 0;
        if (!reply && length) { fprintf(stderr, "null reply with nonzero size\n"); exit(3); }
        write_file("reply.bin", reply, length);
        write_file("error.bin", error, error_size);
        FILE *result = fopen("compiler-result.json", "w");
        if (!result) die("open", "compiler-result.json");
        fprintf(result, "{\"status\":%u,\"reply_present\":%d,\"reply_bytes\":%zu,"
                "\"error_present\":%d,\"error_bytes\":%zu,\"wall_seconds\":%.9f,"
                "\"user_seconds\":%.9f,\"system_seconds\":%.9f}\n",
                status, reply != NULL, length, error != NULL, error_size, wall,
                seconds(after.ru_utime) - seconds(before.ru_utime),
                seconds(after.ru_stime) - seconds(before.ru_stime));
        if (fclose(result)) die("close", "compiler-result.json");
        fprintf(stderr, "reply status=%u bytes=%zu error_bytes=%zu\n", status, length, error_size);
        dispatch_semaphore_signal(done);
    });
    dispatch_semaphore_wait(done, DISPATCH_TIME_FOREVER);
    /* Process isolation also disposes compiler-owned state on error replies. */
    return 0;
}
