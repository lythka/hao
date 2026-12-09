/* hao_worker.h: the one way a heavy program of hao (a worker) talks to the app.
 *
 * A worker gets one request, one JSON object on one line of standard input, and one folder to write below. It says
 * how far it is with JSON lines on file descriptor 3, and nothing else is written there: this library writes them.
 * Standard output and standard error are the worker's own; the app puts them in its log. Standard input stays open:
 * when it closes, the person stopped or the app is gone, and the worker has ten seconds to clean up and end.
 *
 * A worker says ids, numbers and names. The app has the words.
 *
 *     int main(void) {
 *         if (!hao_begin("shader-repair", "2026-12-08")) return HAO_EXIT_STOP;
 *         const char *source = hao_req_string("source");
 *         if (!hao_req_check()) return HAO_EXIT_STOP;
 *         hao_phase_t plan[] = {{"read", "bytes", size, 3}, {"repair", "functions", HAO_UNKNOWN, 20}};
 *         hao_plan(plan, 2);
 *         hao_phase("read");   ... hao_add(n) ...
 *         hao_phase("repair"); hao_total(5117); ... hao_item(name); hao_add(1); if (hao_stopping()) ...
 *         hao_file("default.metallib");
 *         return hao_done();
 *     }
 *
 * Every function may be called from any thread once hao_begin has returned. C11; C, C++ and Objective-C.
 * README.md beside this file is the contract in full.
 */
#ifndef HAO_WORKER_H
#define HAO_WORKER_H

#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

#define HAO_WORKER_VERSION 1 /* the "hao" number of the first message */

#define HAO_EXIT_OK 0   /* the result was sent */
#define HAO_EXIT_STOP 1 /* a stop was sent */

#define HAO_GRACE_SECONDS 10 /* from standard input closing to the end of the worker */

#define HAO_UNKNOWN (-1) /* a total that is not known yet: left out, never guessed */

/* One phase of the plan. WEIGHT is its measured share of the time, in any unit (seconds will do). A phase that counts
 * nothing has UNIT NULL and TOTAL HAO_UNKNOWN. */
typedef struct {
    const char *id;   /* "layout": lower-case letters, digits and -, at most 64 */
    const char *unit; /* what it counts: "bytes", "libraries", "functions"; NULL: nothing is counted */
    int64_t total;    /* how many, or HAO_UNKNOWN */
    double weight;    /* more than 0 */
} hao_phase_t;

/* ---- The start ---------------------------------------------------------------------------------------------- */

/* Says the first message, reads the request and starts watching standard input. WORKER is the worker's name
 * ("shader-repair"), BUILD a stamp of this build of it. False: the request could not be read, the stop "bad-request"
 * was sent and the worker returns HAO_EXIT_STOP. Call it once, first, from the main thread. */
bool hao_begin(const char *worker, const char *build);

/* Opt-in cache-producer session: submit one request and read its complete
 * normal message stream before submitting the next. EOF between requests ends
 * the run. EOF during a request cancels that operation. */
#ifdef HAO_WORKER_SESSION_API
typedef enum { HAO_SESSION_REQUEST, HAO_SESSION_END, HAO_SESSION_STOP } hao_session_state;
hao_session_state hao_session_next(const char *worker, const char *build);
#endif

/* ---- The request -------------------------------------------------------------------------------------------- */

/* The folder to write below, absolute: the request's "out". It is also the working directory the app starts a worker
 * in. Nothing is written anywhere else. */
const char *hao_out(void);

/* The request's fields. A field that is missing or of another kind is remembered as the request's fault and a
 * harmless value is returned ("", 0, false, no list), so a worker reads all its fields and then asks hao_req_check
 * once. The _or forms are for fields that may be left out. Strings and lists belong to the library and stay valid. */
bool hao_req_has(const char *key);
const char *hao_req_string(const char *key);
const char *hao_req_string_or(const char *key, const char *otherwise);
int64_t hao_req_int(const char *key);
int64_t hao_req_int_or(const char *key, int64_t otherwise);
bool hao_req_bool_or(const char *key, bool otherwise);
/* A list of strings; a missing field is an empty list. Returns how many, and the list in *LIST. */
size_t hao_req_strings(const char *key, const char *const **list);
/* A value of any shape as its JSON text, for the worker's own reader; NULL when the field is missing. */
const char *hao_req_json(const char *key);

/* True when every field asked for was there and right, and the request had no field that was never asked for. False:
 * the stop "bad-request" was sent (facts: field, problem) and the worker returns HAO_EXIT_STOP. */
bool hao_req_check(void);

/* ---- How far it is ------------------------------------------------------------------------------------------ */

/* The plan: every phase, in the order they run. Once, before the first phase. */
void hao_plan(const hao_phase_t *phases, size_t count);

/* Begins the phase ID, which is the next one of the plan. A phase is never skipped and never entered twice; a phase
 * with a total is left only when the count has reached it. */
void hao_phase(const char *id);

/* The running phase's total, learned now: for a phase planned with HAO_UNKNOWN. Once. */
void hao_total(int64_t total);

/* N more of the running phase are done. Cheap: at most ten messages a second leave, and only the newest counts. */
void hao_add(int64_t n);

/* What the running phase is on: a library, a function, a file. At most 256 bytes are kept. */
void hao_item(const char *name);

/* A line for the log. At most 4096 bytes are kept. */
enum { HAO_INFO = 0, HAO_WARN = 1, HAO_ERROR = 2 };
void hao_log(int level, const char *format, ...) __attribute__((format(printf, 2, 3)));

/* True once standard input has closed: stop what is running, remove what is half made, and end with
 * hao_stop("stopped", NULL). The library ends the worker and what it started HAO_GRACE_SECONDS after the close. */
bool hao_stopping(void);

/* ---- The end ------------------------------------------------------------------------------------------------ */

/* A file of the result, PATH relative to hao_out(). hao_file reads it for its size and sha256; false when it cannot be
 * read (errno is set). hao_file_known is for a worker that took the checksum while it wrote: SHA256 is 64 lower-case
 * hexadecimal digits. The app reads every file back and trusts neither. */
bool hao_file(const char *path);
void hao_file_known(const char *path, int64_t size, const char *sha256);

/* A count for the note the person reads at the end: hao_count("libraries", 3400). */
void hao_count(const char *name, int64_t n);

/* Sends the result: the files and counts given so far. Every phase must have run. Returns HAO_EXIT_OK, for main to
 * return. */
int hao_done(void);

/* Sends a stop: a CODE (lower-case letters, digits and -) and facts as pairs of strings, ended by NULL:
 *     return hao_stop("input-differs", "file", name, NULL);
 * The app has the words for each code. Returns HAO_EXIT_STOP. Codes every worker uses the same way:
 *     "stopped"       standard input closed and the worker cleaned up
 *     "bad-request"   the request cannot be used (facts: field, problem)
 *     "cannot-write"  a file or folder below hao_out() cannot be written (facts: path, reason)
 *     "no-space"      the disk is full (facts: path)
 *     "fault"         the worker itself is wrong (facts: what) */
int hao_stop(const char *code, ...) __attribute__((sentinel));

/* The stop for a write that failed with errno ERROR at PATH: "no-space" or "cannot-write". Returns HAO_EXIT_STOP. */
int hao_stop_io(const char *path, int error);

#ifdef __cplusplus
}
#endif

#endif
