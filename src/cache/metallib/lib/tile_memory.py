"""Fix function constants that select tile memory to false.

The Intel GPUs have no tile memory (imageblocks). VectorKit's fragment functions take imageblock data only when a
function constant asks for it, and the 3802 compiler crashes when one does (SelectionDAGISel::LowerArguments, on the
by-value struct argument), so the application's main thread waits for the compiler service to start again.
VectorKit asks for it by accident: 27.2's RouteRenderLayer::updateRoutelineDrawinAnimation never sets
RouteLineFunctionConstants' useFV2BlendLayer, so the route's draw-in animation passes whatever was on the stack.

A guarded imageblock argument or result names its predicate in metadata:

    !18 = !{!"air.function_constant", !19, !"air.imageblock_data", ...}
    !19 = !{i8 addrspace(2)* @__metal_implicit_fc_pred_0, !"bool", !"Ribbon::useFV2BlendLayer"}

and the module's air.static_init function stores the normalized constant there. Read the constant as 0 in that
function: the imageblock goes, and the body takes the path it takes when the constant is false. The constant
stays in air.function_constants, so clients still set it. Left as they are: unguarded imageblocks (Flyover v2's own
passes have no other path) and compute kernels' air.imageblock arguments, whose constants (MPSImage's kIsCompressed,
MetalFX's using_tile) say more than "use tile memory".
"""
import re

GUARD = re.compile(r'"air\.function_constant", !(\d+), !"air\.imageblock_data"')


def predicates(text):
    """The predicate globals that guard an imageblock argument or result."""
    found = {}
    for node in sorted(set(GUARD.findall(text)), key=int):
        match = re.search(r'^!' + node + r' = !\{i8 addrspace\(2\)\* (@[\w.$]+), !"bool", !"([^"]*)"\}$', text, re.M)
        if not match:
            raise ValueError('unrecognized imageblock predicate: !' + node)
        found[match[1]] = match[2]
    return found


def once(pattern, text, what):
    matches = list(re.finditer(pattern, text, re.M))
    if len(matches) != 1:
        raise ValueError('%s: %d matches' % (what, len(matches)))
    return matches[0]


def rewrite(text):
    fixed = []
    for pred, name in predicates(text).items():
        store = once(r'^  store i8 (%\w+), i8 addrspace\(2\)\* ' + re.escape(pred) + r',', text, 'store to ' + pred)
        start = text.rindex('\ndefine ', 0, store.start()) + 1
        end = text.index('\n}', store.start())
        if 'section "air.static_init"' not in text[start:text.index('\n', start)]:
            raise ValueError('predicate set outside air.static_init: ' + name)
        body = text[start:end]
        value = once(r'^  ' + store[1] + r' = (?:tail )?call i8 @air\.normalize_function_constant_predicate\.i8'
                     r'\(i8 (%\w+)\)', body, 'normalized predicate ' + name)[1]
        load = once(r'^  ' + value + r' = (load i8, i8 addrspace\(2\)\* @[\w.$]+\.MTL_FC_INIT_\d+_b,[^\n]*'
                    r'|and i8 0, 0)$', body, 'function constant ' + name)
        if load[1] == 'and i8 0, 0':
            continue
        body = body[:load.start()] + '  ' + value + ' = and i8 0, 0' + body[load.end():]
        text = text[:start] + body + text[end:]
        fixed.append(name)
    return text, dict(constants=fixed)
