/*
 * hao — definitions files: boundary definitions installed as data, without a new
 * libhao (src/defs.c; docs/ISSUES.md "Definitions files").
 *
 * A definitions file is one file, <build>-<version>.haodefs:
 *   hao-defs 1 build=<kern.osversion> version=<N>\n
 *   sha256 <64 lowercase hex>\n
 *   lines of the grammars below
 * The sha256 is of every byte after line 2. The lines are printable ASCII;
 * "#" starts a comment; fields are separated by spaces or tabs; every line
 * must parse or the definitions file is refused:
 *   Swift walk facts (swiftvalue/Facts.c):
 *     type KEY VERDICT [XI-CLASS XI-OFFSET]
 *     require KEY INSTALL-NAME UUID        exactly one per type
 *     layout KEY SIZE STRIDE FLAGS XI      exactly one per type (decimal, as hao-swift-key records them)
 *     override KEY                         the row replaces a generated row of KEY
 *     image KEY CASE ARM64 ARM64-MASK X86_64 X86_64-MASK   (hex, SIZE bytes each)
 *   Swift call map (swiftcall.c):
 *     call SYMBOL UUID KIND VERDICT
 *     value ROLE KEY OWNERSHIP VERDICT WORD...
 *   ObjC integer enums (objc.c):
 *     objc-enum OWNER SELECTOR SLOT KIND
 *   interface units (bridge.h):
 *     ifunit UUID BASE64-OF-THE-UNIT-FILE
 *
 * Directories: HAO_DEFS_SYS_DIR (the baseline, System volume) and
 * HAO_DEFS_DATA_DIR (updates, Data volume), each trusted as a system AOT
 * cache directory is (hao/aot.h: root-owned from /, no group or other
 * write, no write-granting ACL, no symlink) and each definitions file file root:wheel.
 * From each, the highest version for the running build that passes every
 * check is used; the update's tables replace the baseline's, a table at a
 * time, when its version is above the baseline's.
 */
#ifndef HAO_DEFS_H
#define HAO_DEFS_H

#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

#define HAO_DEFS_FORMAT 1
#define HAO_DEFS_SYS_DIR "/usr/lib/hao/definitions"
#define HAO_DEFS_DATA_DIR "/Library/Application Support/hao/definitions"
#define HAO_DEFS_SUFFIX ".haodefs"
#define HAO_DEFS_MAX_FILE (64ull << 20)

enum { HAO_DEFS_WALK, HAO_DEFS_CALL, HAO_DEFS_OBJC_ENUM, HAO_DEFS_IFUNIT, HAO_DEFS_NTABLES };

/* A definitions file's text (after its header), NUL-terminated, kept for the life of the process (never freed). */
typedef struct {
    const char *text;
    size_t len;
    const char *path;
    long version;
} hao_defs_src;

/* Once per process, before guest code runs (main.c run_guest), and from the
 * table loaders below for processes that start differently. Not in a signal
 * handler: it reads files and allocates. */
void hao_defs_init(void);
/* The definitions file whose rows of TABLE this process uses, or NULL. Calls
 * hao_defs_init. */
const hao_defs_src *hao_defs_source(int table);
/* The chosen definitions file's interface unit for UUID, validated (hao_ifunit_check), in
 * memory that stays mapped; false when it has none. Under the caller's lock,
 * at bind time, never in a signal handler. */
bool hao_defs_ifunit(const uint8_t uuid[16], const void **buf, uint64_t *size);
/* A fork that cut off a unit lookup: its lock is reset (the copies are kept). */
void hao_defs_fork_child(void);
/* `hao --defs-check [--no-owner-check] FILE` (src/main.c hao_cli_main): the content and the
 * ownership of FILE, whatever its name; 0 accepted, 1 refused, 2 usage. `hao --defs-formats`:
 * the formats this runtime reads, one a line; 0. */
int hao_defs_check_main(int argc, char **argv);

/* ---------------------------------------------------- lines and fields
 * The table parsers walk the text with these. A field is not
 * NUL-terminated. */
typedef struct { const char *s; size_t n; } hao_defs_tok;
typedef struct { const char *p, *end; unsigned line; } hao_defs_lines;
#define HAO_DEFS_MAX_TOKS 40
static inline hao_defs_lines hao_defs_lines_of(const hao_defs_src *s)
{
    hao_defs_lines l = {s->text, s->text + s->len, 0};
    return l;
}
/* The next line with a field: its fields, *ntok of them (HAO_DEFS_MAX_TOKS
 * + 1 when there are more), and its number in it->line. false at the end. */
bool hao_defs_next(hao_defs_lines *it, hao_defs_tok *tok, int *ntok);
bool hao_defs_is(const hao_defs_tok *t, const char *word);
/* A NUL-terminated copy (malloc), or NULL. */
char *hao_defs_dup(const hao_defs_tok *t);
/* Copy into BUF (cap bytes with the NUL); false when it does not fit. */
bool hao_defs_cpy(const hao_defs_tok *t, char *buf, size_t cap);
/* Decimal without sign or leading zeros (or "0"), at most max. */
bool hao_defs_u64(const hao_defs_tok *t, uint64_t max, uint64_t *out);
/* 32 hex digits (either case). */
bool hao_defs_uuid(const hao_defs_tok *t, uint8_t out[16]);

/* Per-table parsers of a definitions file's text: each reads only its own lines. With
 * install false they only check (hao --defs-check, and every definitions file before
 * it is chosen); with install true they also make the rows this process
 * uses. rows: the table's rows. -1 and why: the first bad line. */
int hao_walk_defs_parse(const hao_defs_src *s, bool install, unsigned *rows, unsigned *shadowed, char *why, size_t n);
int hao_swiftcall_defs_parse(const hao_defs_src *s, unsigned *rows, char *why, size_t n);
int hao_objc_enum_defs_parse(const hao_defs_src *s, unsigned *rows, char *why, size_t n);

#endif
