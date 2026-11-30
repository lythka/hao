/* tests/guest/tsanpc.sh: what the stand-in runtime (tsanpc_rt.c) recorded, from an image of its own, as
 * a test's questions are not calls into a sanitizer runtime. */
void *tsanpc_rt_last(void);
int tsanpc_rt_depth(void);
void *tsanpc_last(void) { return tsanpc_rt_last(); }
int tsanpc_depth(void) { return tsanpc_rt_depth(); }
