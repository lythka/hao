/* broken_worker.c: a worker that breaks the contract in the way its request's "break" names. The conformance test
 * must catch every one of them. It does not use the library, which would not let it: it writes the lines itself.
 */
#include <fcntl.h>
#include <signal.h>
#include <stdarg.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

static void say(const char *format, ...) {
    char line[70000];
    va_list ap;
    va_start(ap, format);
    int n = vsnprintf(line, sizeof line - 1, format, ap);
    va_end(ap);
    line[n++] = '\n';
    for (int off = 0; off < n;) {
        ssize_t w = write(3, line + off, (size_t)(n - off));
        if (w <= 0) _exit(9);
        off += (int)w;
    }
}

/* The string field KEY of the one-line REQUEST: enough of a reader for this program's own two fields. */
static void field(const char *request, const char *key, char *to, size_t n) {
    char find[64];
    snprintf(find, sizeof find, "\"%s\":\"", key);
    const char *p = strstr(request, find);
    to[0] = 0;
    if (!p) return;
    p += strlen(find);
    size_t i = 0;
    while (*p && *p != '"' && i + 1 < n) to[i++] = *p++;
    to[i] = 0;
}

static void put(const char *path, const char *text) {
    FILE *f = fopen(path, "w");
    if (!f) _exit(8);
    fputs(text, f);
    fclose(f);
}

#define HELLO "{\"hao\":1,\"worker\":\"broken-worker\",\"build\":\"1\"}"
#define PLAN "{\"plan\":[{\"id\":\"work\",\"unit\":\"files\",\"total\":2,\"weight\":1}]}"
#define HALF "{\"at\":\"work\",\"done\":1}"
#define FULL "{\"at\":\"work\",\"done\":2}"
#define EMPTY "{\"result\":{\"files\":[],\"counts\":{}}}"
/* sha256 of "abc" */
#define ABC "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
#define ZERO "0000000000000000000000000000000000000000000000000000000000000000"

int main(void) {
    static char request[65536], how[64], out[4096], path[4200];
    ssize_t n = read(0, request, sizeof request - 1);
    request[n > 0 ? n : 0] = 0;
    field(request, "break", how, sizeof how);
    field(request, "out", out, sizeof out);
#define IS(name) (strcmp(how, name) == 0)

    if (IS("silent")) for (;;) pause();
    if (IS("garbage")) {
        say("this is not a message");
        return 0;
    }
    if (IS("wrong-version")) {
        say("{\"hao\":2,\"worker\":\"broken-worker\",\"build\":\"1\"}");
        return 0;
    }
    say(HELLO);
    if (IS("no-plan")) {
        say(HALF);
        return 0;
    }
    if (IS("empty-plan")) {
        say("{\"plan\":[]}");
        return 0;
    }
    if (IS("bad-weight")) {
        say("{\"plan\":[{\"id\":\"work\",\"unit\":\"files\",\"total\":2,\"weight\":0}]}");
        return 0;
    }
    say(PLAN);
    if (IS("plan-twice")) say(PLAN);
    if (IS("unknown-field")) say("{\"at\":\"work\",\"done\":1,\"speed\":9}");
    if (IS("field-twice")) say("{\"at\":\"work\",\"done\":1,\"done\":2}");
    if (IS("capital")) say("{\"At\":\"work\",\"done\":1}");
    if (IS("fraction")) say("{\"at\":\"work\",\"done\":1.5}");
    if (IS("not-utf8")) say("{\"at\":\"work\",\"done\":1,\"item\":\"\xff\xfe\"}");
    if (IS("unknown-phase")) say("{\"at\":\"other\",\"done\":1}");
    if (IS("back")) {
        say(FULL);
        say(HALF);
    }
    if (IS("past-total")) say("{\"at\":\"work\",\"done\":3}");
    if (IS("total-twice")) say("{\"at\":\"work\",\"done\":1,\"total\":5}");
    if (IS("long-line")) {
        static char big[5 << 20];
        memset(big, 'x', sizeof big - 1);
        write(3, "{\"log\":\"", 8);
        for (size_t off = 0; off < sizeof big - 1;) {
            ssize_t w = write(3, big + off, sizeof big - 1 - off);
            if (w <= 0) return 9;
            off += (size_t)w;
        }
        say("\"}");
    }
    if (IS("flood"))
        for (int i = 0; i < 20000; i++) say(HALF);
    if (IS("hang")) {
        say(HALF);
        for (;;) pause(); /* it never looks at its input */
    }
    if (IS("short")) { /* it says it has finished at 1 of 2 */
        say(HALF);
        say(EMPTY);
        return 0;
    }
    if (IS("no-end")) {
        say(FULL);
        return 0;
    }
    if (IS("crash")) {
        say(HALF);
        abort();
    }
    say(FULL);
    if (IS("exit-code")) {
        say(EMPTY);
        return 3;
    }
    if (IS("stop-exit-0")) {
        say("{\"stop\":{\"code\":\"fault\",\"facts\":{}}}");
        return 0;
    }
    if (IS("after-end")) {
        say(EMPTY);
        say(FULL);
        return 0;
    }
    if (IS("stay")) { /* it ends its messages and never leaves */
        say(EMPTY);
        close(3);
        for (;;) pause();
    }
    snprintf(path, sizeof path, "%s/a.txt", out);
    if (!IS("lie-missing")) put(path, "abc");
    if (IS("lie-sha")) {
        say("{\"result\":{\"files\":[{\"path\":\"a.txt\",\"size\":3,\"sha256\":\"" ZERO "\"}],\"counts\":{}}}");
        return 0;
    }
    if (IS("lie-size")) {
        say("{\"result\":{\"files\":[{\"path\":\"a.txt\",\"size\":4,\"sha256\":\"" ABC "\"}],\"counts\":{}}}");
        return 0;
    }
    if (IS("lie-path")) {
        say("{\"result\":{\"files\":[{\"path\":\"../a.txt\",\"size\":3,\"sha256\":\"" ABC "\"}],\"counts\":{}}}");
        return 0;
    }
    if (IS("lie-link")) { /* the file it names is a link to one outside its folder */
        snprintf(path, sizeof path, "%s/../outside.txt", out);
        put(path, "abc");
        snprintf(path, sizeof path, "%s/link.txt", out);
        if (symlink("../outside.txt", path) != 0) return 8;
        say("{\"result\":{\"files\":[{\"path\":\"link.txt\",\"size\":3,\"sha256\":\"" ABC "\"}],\"counts\":{}}}");
        return 0;
    }
    if (IS("file-twice")) {
        say("{\"result\":{\"files\":[{\"path\":\"a.txt\",\"size\":3,\"sha256\":\"" ABC "\"},{\"path\":\"a.txt\",\"size\":3,"
            "\"sha256\":\"" ABC "\"}],\"counts\":{}}}");
        return 0;
    }
    if (IS("outside")) { /* a file beside its folder, and an honest result */
        snprintf(path, sizeof path, "%s/../outside.txt", out);
        put(path, "abc");
    }
    if (IS("child") || IS("child-away")) { /* something it started outlives it */
        pid_t pid = fork();
        if (pid == 0) {
            close(3);
            /* Out of the worker's group, standard output still held: the app can see that it is there, and cannot
             * end it. So this one ends itself soon. */
            if (IS("child-away")) setsid();
            sleep(IS("child-away") ? 8 : 600);
            _exit(0);
        }
    }
    say("{\"result\":{\"files\":[{\"path\":\"a.txt\",\"size\":3,\"sha256\":\"" ABC "\"}],\"counts\":{\"files\":1}}}");
    return 0;
}
