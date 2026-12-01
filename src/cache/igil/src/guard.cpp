// Preserve the ancestor buffers' lifetime if Apple's traversal throws.
extern "C" {
int igil_invoke(void *, void *, void **, const void *);
void igil_release(void *) noexcept;

int igil_guarded_invoke(void *function, void *target, void **out,
                        void *ancestors, int ready) {
    struct Cleanup {
        void *ancestors;
        ~Cleanup() { igil_release(ancestors); }
    } cleanup{ancestors};
    return igil_invoke(function, target, out, ready ? ancestors : nullptr);
}
}
