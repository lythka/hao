/* Native helper for tests/guest/stackguard.sh: functions no interface unit or table types, so hao's
 * bridge scans every argument slot (x0-x7 and the first stack slots) for guest code. They ignore what
 * the slots hold. sg_stack gives the calling thread's native stack bounds: under hao the guest's own
 * pthread_get_stackaddr_np answers with its guest stack (src/loader/machthread.c). */
#include <pthread.h>

void sg_stack(unsigned long *top, unsigned long *size)
{
    *top = (unsigned long)pthread_get_stackaddr_np(pthread_self());
    *size = pthread_get_stacksize_np(pthread_self());
}
long sg_sink8(long a, long b, long c, long d, long e, long f, long g, long h)
{
    (void)a, (void)b, (void)c, (void)d, (void)e, (void)f, (void)g, (void)h;
    return 42;
}

long sg_sink10(long a, long b, long c, long d, long e, long f, long g, long h, long i, long j)
{
    (void)a, (void)b, (void)c, (void)d, (void)e, (void)f, (void)g, (void)h;
    return i == j ? 1 : 2;
}
