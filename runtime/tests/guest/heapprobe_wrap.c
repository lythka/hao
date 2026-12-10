/* An x86_64 library inserted with DYLD_INSERT_LIBRARIES that wraps the
 * SIGSEGV/SIGBUS handlers every image installs, as ThreadSanitizer's runtime
 * does: its own handler goes to the kernel with every signal in sa_mask and
 * calls the installed one with the same context. Used by heapprobe.sh's
 * "wrapped" mode: hao's probe faults must then return through the kernel,
 * whose __sigreturn unblocks SIGSEGV again (a user-space resume would leave
 * it blocked and the next probe fault would be re-executed forever). */
#include <signal.h>
#include <string.h>

static void (*wrapped[NSIG])(int, siginfo_t *, void *);

static void wrapper(int sig, siginfo_t *info, void *ctx)
{
    if (sig > 0 && sig < NSIG && wrapped[sig]) wrapped[sig](sig, info, ctx);
}

static int wrap_sigaction(int sig, const struct sigaction *act, struct sigaction *oact)
{
    if ((sig != SIGSEGV && sig != SIGBUS) || !act || !(act->sa_flags & SA_SIGINFO))
        return sigaction(sig, act, oact);
    struct sigaction w;
    memcpy(&w, act, sizeof w);
    sigfillset(&w.sa_mask);
    w.sa_sigaction = wrapper;
    int r = sigaction(sig, &w, oact);
    if (!r) wrapped[sig] = act->sa_sigaction;
    return r;
}

__attribute__((used, section("__DATA,__interpose"))) static const struct {
    const void *replacement, *original;
} interposers[] = {{(const void *)wrap_sigaction, (const void *)sigaction}};
