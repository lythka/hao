#include "hao/runtime.h"
#include "hao/swiftvalue.h"
#include "swiftvalue/Recipe.h"

/* Exercise the real publication graph, without a guest or a live value. */
int svsettle_prepare(const void *type)
{
    hao_thread thread = {0};
    hao_swift_value_scope scope = {0};
    hao_swift_value_begin(&thread,&scope,type,NULL);
    int settled = hao_sv_type_settled(type,0);
    /* No witness ran and there is no output value to certify. The private
     * thread/scope are stack storage; only the immutable graph is retained. */
    thread.swift_values = scope.previous;
    return settled;
}
