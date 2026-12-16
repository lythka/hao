"""Intel runtime bodies for the AIR functions 27's toolchain emits that OCLP's runtime (runtime.igil64.split) lacks.

3802 links every `air.a.b` function a module calls from the runtime block `air_a_b`; a missing block ends the compile
("undefined reference"). Each family here is generated from one template over its whole type matrix, in the IR the
legacy assembler reads (typed pointers, no newer instructions). sources(existing) returns {symbol: IR} without the
symbols in EXISTING (the hand-written quad-shuffle helpers and collective_runtime's) and without OCLP's own blocks
(OCLP_FAMILIES), so the runtime build never sees a duplicate.

Lane model (as collective_runtime): `llvm.igil.active.channel.mask()` is the SIMD-group's active mask, uniform across
its lanes; `llvm.igil.get.simd.id()` the lane; `llvm.igil.get.simd.size()` the width the compiler chose (8, 16 or
32); `llvm.igil.simd.shuffle(i32 value, i32 lane)` reads a 32-bit value from a lane. Every shuffle runs in every
active lane; membership (quad, prefix, fill) selects after it. Semantics: Metal Shading Language specification,
sections 6.9 (SIMD-group and quad-group functions), 6.15 (atomics), 6.5 (math), 6.12 (texture LOD queries).

Families:
  reductions   {simd,quad}_{sum,product,min,max} for every type, {and,or,xor} for integer types
  scans        {simd,quad}_prefix_{inclusive,exclusive}_{sum,product}
  shuffles     quad_{shuffle,broadcast,shuffle_up,shuffle_down,shuffle_xor,shuffle_rotate_up,shuffle_rotate_down},
               {simd,quad}_shuffle_and_fill_{up,down}, simd_shuffle_rotate_{up,down}, {simd,quad}_broadcast_first
  masks        quad_is_first, quad_ballot, quad_active_threads_mask, simd_active_threads_mask.i64, get_simdgroup_size
  math         frexp, ilogb (f16, f32, vectors), interleave and deinterleave (i16, i32, i64)
  atomics      float add and sub (a compare-and-swap loop on the bit pattern), float load and store (global, local);
               the call forms metal-compiler-compat's legacy_sync leaves (no memory-flags operand)
  waits        atomic notify (one, all) and yield_simdgroup: no-ops (no wait is implemented, so nothing waits)
  texture LOD  calculate_{clamped,unclamped}_lod for the 9 shapes, from the fragment derivatives and the texture's
               size (LOD_SHAPES)
  positions    thread positions in function form: get_{local_size,group_id}.i16, thread_index_in_simdgroup,
               simdgroup_index_in_threadgroup, simdgroups_per_threadgroup, local_linear_id (i16, i32),
               get_simdgroup_size.i32
  bits         extract_bits and insert_bits on 64-bit integers (signed and unsigned)
  packed       unpack.unorm.rg11b10f and unpack.unorm.rgb9e5 (float3, half3)
"""
import re

# OCLP's own simd blocks: these five families over all 32 types (never generated here)
OCLP_FAMILIES = ('simd_shuffle', 'simd_shuffle_up', 'simd_shuffle_down', 'simd_shuffle_xor', 'simd_broadcast')

BASES = ('f16', 'f32', 's_i8', 'u_i8', 's_i16', 'u_i16', 's_i32', 'u_i32')
TRIPLE = 'target triple = "gpu_64-applecl-macosx"\n'
LANE = 'declare i32 @llvm.igil.get.simd.id() nounwind readnone'
MASK = 'declare i32 @llvm.igil.active.channel.mask() nounwind convergent'
SIZE = 'declare i32 @llvm.igil.get.simd.size() nounwind readnone'
SHUF = 'declare i32 @llvm.igil.simd.shuffle(i32, i32) nounwind readnone convergent'


class T:
    """An AIR value type: base (f16, f32, s_i8 ... u_i32) and width 1-4."""
    def __init__(self, base, n=1):
        self.base, self.n = base, n
        self.float = base[0] == 'f'
        self.bits = int(re.search(r'\d+$', base).group())
        self.signed = base.startswith('s_')
        self.scalar = {'f16': 'half', 'f32': 'float'}.get(base, f'i{self.bits}')
        self.ll = self.scalar if n == 1 else f'<{n} x {self.scalar}>'

    @property
    def suffix(self):
        if self.n == 1:
            return self.base
        return f'v{self.n}{self.base}' if self.float else f'{self.base[:2]}v{self.n}i{self.bits}'


def types(integer_only=False):
    return [T(b, n) for b in BASES for n in (1, 2, 3, 4) if not (integer_only and b[0] == 'f')]


class Body:
    """Lines of one function body with a counter for fresh names."""
    def __init__(self):
        self.lines, self.k = [], 0

    def tmp(self, stem='t'):
        self.k += 1
        return f'%{stem}{self.k}'

    def emit(self, line):
        self.lines.append('  ' + line)

    def label(self, name):
        self.lines.append(name + ':')

    def comps(self, t, value):
        """(scalar values) of VALUE of type T."""
        if t.n == 1:
            return [value]
        out = []
        for i in range(t.n):
            v = self.tmp('e')
            self.emit(f'{v} = extractelement {t.ll} {value}, i32 {i}')
            out.append(v)
        return out

    def vector(self, t, scalars):
        if t.n == 1:
            return scalars[0]
        cur = 'undef'
        for i, s in enumerate(scalars):
            v = self.tmp('v')
            self.emit(f'{v} = insertelement {t.ll} {cur}, {t.scalar} {s}, i32 {i}')
            cur = v
        return cur

    def to_i32(self, t, s):
        if t.float:
            b = self.tmp('b')
            self.emit(f'{b} = bitcast {t.scalar} {s} to i{t.bits}')
            s = b
        if t.bits < 32:
            w = self.tmp('w')
            self.emit(f'{w} = zext i{t.bits} {s} to i32')
            s = w
        return s

    def from_i32(self, t, s):
        if t.bits < 32:
            n = self.tmp('n')
            self.emit(f'{n} = trunc i32 {s} to i{t.bits}')
            s = n
        if t.float:
            f = self.tmp('f')
            self.emit(f'{f} = bitcast i{t.bits} {s} to {t.scalar}')
            s = f
        return s

    def shuffle(self, t, value, lane):
        out = []
        for c in self.comps(t, value):
            s = self.tmp('s')
            self.emit(f'{s} = call i32 @llvm.igil.simd.shuffle(i32 {self.to_i32(t, c)}, i32 {lane})')
            out.append(self.from_i32(t, s))
        return self.vector(t, out)


def function(ret, name, params, body, decls, attrs='alwaysinline nounwind convergent'):
    head = f'define {ret} @{name}({params}) {attrs} {{'
    return TRIPLE + '\n'.join([head, *body.lines, '}', *sorted(set(decls))]) + '\n'


def identity(op, t):
    if op == 'sum' or op in ('or', 'xor'):
        return ('-0.0' if t.scalar == 'float' else '0xH8000') if t.float else '0'
    if op == 'product':
        return ('1.0' if t.scalar == 'float' else '0xH3C00') if t.float else '1'
    if op == 'and':
        return '-1'
    if t.float:
        inf = '0x7FF0000000000000' if t.scalar == 'float' else '0xH7C00'
        neg = '0xFFF0000000000000' if t.scalar == 'float' else '0xHFC00'
        return inf if op == 'min' else neg
    hi = (1 << (t.bits - 1)) - 1 if t.signed else (1 << t.bits) - 1
    lo = -(1 << (t.bits - 1)) if t.signed else 0
    v = hi if op == 'min' else lo
    return str(v - (1 << t.bits) if v >= (1 << (t.bits - 1)) else v)


def combine(b, op, t, a, x):
    """a OP x for scalars of type T."""
    r = b.tmp('r')
    if op in ('sum', 'product'):
        inst = {('sum', True): 'fadd', ('sum', False): 'add', ('product', True): 'fmul', ('product', False): 'mul'}[(op, t.float)]
        b.emit(f'{r} = {inst} {t.scalar} {a}, {x}')
    elif op in ('and', 'or', 'xor'):
        b.emit(f'{r} = {op} {t.scalar} {a}, {x}')
    elif t.float:
        fa, fx = a, x
        if t.scalar == 'half':
            fa, fx = b.tmp('h'), b.tmp('h')
            b.emit(f'{fa} = fpext half {a} to float')
            b.emit(f'{fx} = fpext half {x} to float')
        m = b.tmp('m')
        b.emit(f'{m} = call float @llvm.igil.{op}f(float {fa}, float {fx})')
        if t.scalar == 'half':
            b.emit(f'{r} = fptrunc float {m} to half')
        else:
            r = m
    else:
        c = b.tmp('c')
        pred = ('s' if t.signed else 'u') + ('lt' if op == 'min' else 'gt')
        b.emit(f'{c} = icmp {pred} {t.scalar} {x}, {a}')
        b.emit(f'{r} = select i1 {c}, {t.scalar} {x}, {t.scalar} {a}')
    return r


def scan(scope, op, t, prefix=None):
    """{simd,quad}_{op} or {simd,quad}_prefix_{prefix}_{op}: walk the active lanes in order, shuffle each lane's
    value to every lane and fold it in where the lane is a member (same quad; below the lane for a prefix)."""
    name = f'air_{scope}_' + (f'prefix_{prefix}_' if prefix else '') + f'{op}_{t.suffix}'
    b = Body()
    b.label('entry')
    b.emit('%active = call i32 @llvm.igil.active.channel.mask()')
    b.emit('%self = call i32 @llvm.igil.get.simd.id()')
    b.emit('br label %loop')
    b.label('loop')
    b.emit('%mask = phi i32 [ %active, %entry ], [ %rest, %next ]')
    b.emit('%lane = phi i32 [ 0, %entry ], [ %nextlane, %next ]')
    init = identity(op, t)
    b.emit(f'%acc = phi {t.ll} [ {init if t.n == 1 else "%init"}, %entry ], [ %merged, %next ]')
    b.emit('%bit = and i32 %mask, 1')
    b.emit('%present = icmp ne i32 %bit, 0')
    b.emit('br i1 %present, label %read, label %next')
    b.label('read')
    got = b.shuffle(t, '%value', '%lane')
    folded = b.vector(t, [combine(b, op, t, a, x) for a, x in zip(b.comps(t, '%acc'), b.comps(t, got))])
    conds = []
    if scope == 'quad':
        b.emit('%diff = xor i32 %lane, %self')
        b.emit('%quadbits = and i32 %diff, -4')
        b.emit('%samequad = icmp eq i32 %quadbits, 0')
        conds.append('%samequad')
    if prefix:
        b.emit(f'%below = icmp {"ult" if prefix == "exclusive" else "ule"} i32 %lane, %self')
        conds.append('%below')
    if not conds:
        sel = folded
    else:
        cond = conds[0]
        if len(conds) == 2:
            b.emit('%member = and i1 %samequad, %below')
            cond = '%member'
        b.emit(f'%selected = select i1 {cond}, {t.ll} {folded}, {t.ll} %acc')
        sel = '%selected'
    b.emit('br label %next')
    b.label('next')
    b.emit(f'%merged = phi {t.ll} [ %acc, %loop ], [ {sel}, %read ]')
    b.emit('%rest = lshr i32 %mask, 1')
    b.emit('%nextlane = add i32 %lane, 1')
    b.emit('%more = icmp ne i32 %rest, 0')
    b.emit('br i1 %more, label %loop, label %done')
    b.label('done')
    b.emit(f'ret {t.ll} %merged')
    lines = b.lines
    if t.n > 1:  # the identity vector, built before the loop
        pre = Body()
        pre.k = 1000
        v = pre.vector(t, [init] * t.n)
        lines = [lines[0], *pre.lines, *lines[1:]]
        lines = [l.replace('%init', v) for l in lines]
        b.lines = lines
    decls = [MASK, LANE, SHUF]
    if t.float and op in ('min', 'max'):
        decls.append(f'declare float @llvm.igil.{op}f(float, float) nounwind readnone')
    return name, function(t.ll, name, f'{t.ll} %value', b, decls)


def lane_shuffle(name, t, extra, source):
    """A shuffle whose source lane SOURCE(b) computes from %lane (and EXTRA's parameters)."""
    b = Body()
    b.emit('%lane = call i32 @llvm.igil.get.simd.id()')
    src = source(b)
    b.emit(f'ret {t.ll} {b.shuffle(t, "%data", src)}')
    return name, function(t.ll, name, f'{t.ll} %data' + extra, b, [LANE, SHUF, SIZE])


def quad_shuffles(t):
    def quad_index(b):  # (lane & -4) | (%x & 3)
        b.emit('%base = and i32 %lane, -4')
        b.emit('%x = zext i16 %index to i32')
        b.emit('%x3 = and i32 %x, 3')
        b.emit('%src = or i32 %base, %x3')
        return '%src'

    def xor(b):
        b.emit('%base = and i32 %lane, -4')
        b.emit('%m = zext i16 %index to i32')
        b.emit('%flip = xor i32 %lane, %m')
        b.emit('%q = and i32 %flip, 3')
        b.emit('%src = or i32 %base, %q')
        return '%src'

    def updown(up):
        def f(b):
            b.emit('%q = and i32 %lane, 3')
            b.emit('%d = zext i16 %index to i32')
            if up:
                b.emit('%inside = icmp uge i32 %q, %d')
                b.emit('%moved = sub i32 %lane, %d')
            else:
                b.emit('%qd = add i32 %q, %d')
                b.emit('%inside = icmp ult i32 %qd, 4')
                b.emit('%moved = add i32 %lane, %d')
            b.emit('%src = select i1 %inside, i32 %moved, i32 %lane')
            return '%src'
        return f

    def rotate(up):
        def f(b):
            b.emit('%base = and i32 %lane, -4')
            b.emit('%d = zext i16 %index to i32')
            b.emit(f'%r = {"sub" if up else "add"} i32 %lane, %d')
            b.emit('%q = and i32 %r, 3')
            b.emit('%src = or i32 %base, %q')
            return '%src'
        return f
    s = t.suffix
    yield lane_shuffle(f'air_quad_shuffle_{s}', t, ', i16 %index', quad_index)
    yield lane_shuffle(f'air_quad_broadcast_{s}', t, ', i16 %index', quad_index)
    yield lane_shuffle(f'air_quad_shuffle_xor_{s}', t, ', i16 %index', xor)
    yield lane_shuffle(f'air_quad_shuffle_up_{s}', t, ', i16 %index', updown(True))
    yield lane_shuffle(f'air_quad_shuffle_down_{s}', t, ', i16 %index', updown(False))
    yield lane_shuffle(f'air_quad_shuffle_rotate_up_{s}', t, ', i16 %index', rotate(True))
    yield lane_shuffle(f'air_quad_shuffle_rotate_down_{s}', t, ', i16 %index', rotate(False))


def simd_rotates(t):
    def rotate(up):
        def f(b):
            b.emit('%w = call i32 @llvm.igil.get.simd.size()')
            b.emit('%d0 = zext i16 %index to i32')
            b.emit('%d = urem i32 %d0, %w')
            if up:
                b.emit('%lw = add i32 %lane, %w')
                b.emit('%r = sub i32 %lw, %d')
            else:
                b.emit('%r = add i32 %lane, %d')
            b.emit('%src = urem i32 %r, %w')
            return '%src'
        return f
    yield lane_shuffle(f'air_simd_shuffle_rotate_up_{t.suffix}', t, ', i16 %index', rotate(True))
    yield lane_shuffle(f'air_simd_shuffle_rotate_down_{t.suffix}', t, ', i16 %index', rotate(False))


def fills(scope, t):
    """shuffle_and_fill_{up,down}(data, filling, delta, modulo): within each run of MODULO lanes, data moved by delta,
    the vacated lanes taking FILLING from the other end of the run (MSL 6.9.2)."""
    for up in (True, False):
        name = f'air_{scope}_shuffle_and_fill_{"up" if up else "down"}_{t.suffix}'
        b = Body()
        b.emit('%lane = call i32 @llvm.igil.get.simd.id()')
        b.emit('%m = zext i16 %modulo to i32')
        b.emit('%d = zext i16 %delta to i32')
        b.emit('%j = urem i32 %lane, %m')
        b.emit('%base = sub i32 %lane, %j')
        if up:
            b.emit('%keep = icmp uge i32 %j, %d')
            b.emit('%datasrc = sub i32 %lane, %d')
            b.emit('%jm = add i32 %j, %m')
            b.emit('%jmd = sub i32 %jm, %d')
        else:
            b.emit('%jd = add i32 %j, %d')
            b.emit('%keep = icmp ult i32 %jd, %m')
            b.emit('%datasrc = add i32 %lane, %d')
            b.emit('%jmd = sub i32 %jd, %m')
        b.emit('%fillsrc = add i32 %base, %jmd')
        # out-of-range sources (the other operand's lanes) are clamped to the lane itself before the shuffle
        b.emit('%dsrc = select i1 %keep, i32 %datasrc, i32 %lane')
        b.emit('%fsrc = select i1 %keep, i32 %lane, i32 %fillsrc')
        dv = b.shuffle(t, '%data', '%dsrc')
        fv = b.shuffle(t, '%filling', '%fsrc')
        b.emit(f'%out = select i1 %keep, {t.ll} {dv}, {t.ll} {fv}')
        b.emit(f'ret {t.ll} %out')
        yield name, function(t.ll, name, f'{t.ll} %data, {t.ll} %filling, i16 %delta, i16 %modulo', b, [LANE, SHUF])


def first_lane(b, quad):
    """%first: the lowest active lane (in the lane's quad)."""
    b.emit('%active = call i32 @llvm.igil.active.channel.mask()')
    if quad:
        b.emit('%base = and i32 %lane, -4')
        b.emit('%shifted = lshr i32 %active, %base')
        b.emit('%qm = and i32 %shifted, 15')
        b.emit('%qb0 = and i32 %qm, 1')
        b.emit('%qb1 = and i32 %qm, 2')
        b.emit('%qb2 = and i32 %qm, 4')
        b.emit('%z0 = icmp ne i32 %qb0, 0')
        b.emit('%z1 = icmp ne i32 %qb1, 0')
        b.emit('%z2 = icmp ne i32 %qb2, 0')
        b.emit('%i2 = select i1 %z2, i32 2, i32 3')
        b.emit('%i1 = select i1 %z1, i32 1, i32 %i2')
        b.emit('%i0 = select i1 %z0, i32 0, i32 %i1')
        b.emit('%first = or i32 %base, %i0')
        return
    # isolate the lowest set bit, then count the bits below it (shifts and masks: no count intrinsic)
    b.emit('%neg = sub i32 0, %active')
    b.emit('%low = and i32 %active, %neg')
    b.emit('%below = sub i32 %low, 1')
    v = '%below'
    for i, (s, m) in enumerate(((1, 0x55555555), (2, 0x33333333), (4, 0x0F0F0F0F), (8, 0x00FF00FF), (16, 0x0000FFFF))):
        b.emit(f'%sh{i} = lshr i32 {v}, {s}')
        b.emit(f'%lo{i} = and i32 {v}, {m}')
        b.emit(f'%hi{i} = and i32 %sh{i}, {m}')
        b.emit(f'%pc{i} = add i32 %lo{i}, %hi{i}')
        v = f'%pc{i}'
    b.emit(f'%first = add i32 {v}, 0')


def broadcast_first(scope, t):
    name = f'air_{scope}_broadcast_first_{t.suffix}'
    b = Body()
    b.emit('%lane = call i32 @llvm.igil.get.simd.id()')
    first_lane(b, scope == 'quad')
    b.emit(f'ret {t.ll} {b.shuffle(t, "%data", "%first")}')
    return name, function(t.ll, name, f'{t.ll} %data', b, [LANE, MASK, SHUF])


def masks():
    out = {}
    out['air_quad_is_first'] = function('i1', 'air_quad_is_first', '', _body([
        '%lane = call i32 @llvm.igil.get.simd.id()', '%active = call i32 @llvm.igil.active.channel.mask()',
        '%base = and i32 %lane, -4', '%bit = shl i32 1, %lane', '%below = sub i32 %bit, 1',
        '%basebit = shl i32 1, %base', '%quadstart = sub i32 %basebit, 1', '%inquad = xor i32 %below, %quadstart',
        '%before = and i32 %active, %inquad', '%first = icmp eq i32 %before, 0', 'ret i1 %first']), [LANE, MASK])
    # quad_ballot: the lanes of the caller's quad whose predicate is true, as bits 0-3
    b = Body()
    b.label('entry')
    for l in ['%active = call i32 @llvm.igil.active.channel.mask()', '%lane = call i32 @llvm.igil.get.simd.id()',
              '%base = and i32 %lane, -4', '%predicate = zext i1 %value to i32', 'br label %loop']:
        b.emit(l)
    b.label('loop')
    for l in ['%k = phi i32 [ 0, %entry ], [ %nextk, %next ]', '%acc = phi i32 [ 0, %entry ], [ %merged, %next ]',
              '%src = or i32 %base, %k', '%srcbit = shl i32 1, %src', '%on = and i32 %active, %srcbit',
              '%present = icmp ne i32 %on, 0', 'br i1 %present, label %read, label %next']:
        b.emit(l)
    b.label('read')
    for l in ['%vote = call i32 @llvm.igil.simd.shuffle(i32 %predicate, i32 %src)', '%votebit = shl i32 %vote, %k',
              '%with = or i32 %acc, %votebit', 'br label %next']:
        b.emit(l)
    b.label('next')
    for l in ['%merged = phi i32 [ %acc, %loop ], [ %with, %read ]', '%nextk = add i32 %k, 1',
              '%more = icmp ult i32 %nextk, 4', 'br i1 %more, label %loop, label %done']:
        b.emit(l)
    b.label('done')
    b.emit('%r = trunc i32 %merged to i16')
    b.emit('ret i16 %r')
    out['air_quad_ballot'] = function('i16', 'air_quad_ballot', 'i1 %value', b, [LANE, MASK, SHUF])
    out['air_quad_active_threads_mask'] = function('i16', 'air_quad_active_threads_mask', '', _body([
        '%lane = call i32 @llvm.igil.get.simd.id()', '%active = call i32 @llvm.igil.active.channel.mask()',
        '%base = and i32 %lane, -4', '%shifted = lshr i32 %active, %base', '%quad = and i32 %shifted, 15',
        '%r = trunc i32 %quad to i16', 'ret i16 %r']), [LANE, MASK])
    out['air_simd_active_threads_mask_i64'] = function('i64', 'air_simd_active_threads_mask_i64', '', _body([
        '%active = call i32 @llvm.igil.active.channel.mask()', '%r = zext i32 %active to i64', 'ret i64 %r']), [MASK])
    out['air_get_simdgroup_size_i16'] = function('i16', 'air_get_simdgroup_size_i16', '', _body([
        '%width = call i32 @llvm.igil.get.simd.size()', '%r = trunc i32 %width to i16', 'ret i16 %r']), [SIZE],
        'alwaysinline nounwind')
    out['air_yield_simdgroup'] = function('void', 'air_yield_simdgroup', 'i32 %hint', _body(['ret void']), [],
                                          'alwaysinline nounwind')
    return out


def _body(lines):
    b = Body()
    for l in lines:
        b.emit(l)
    return b


def math():
    out = {}
    for base in ('f16', 'f32'):
        for n in (1, 2, 3, 4):
            t = T(base, n)
            it = 'i32' if n == 1 else f'<{n} x i32>'
            # frexp: x = m * 2^e, 0.5 <= |m| < 1; zero, infinity and NaN give x and e = 0 (MSL 6.5). In f32
            # (half widens exactly); a subnormal is first scaled by 2^32.
            b = Body()
            ms, es = [], []
            for c in b.comps(t, '%x'):
                f = c
                if t.scalar == 'half':
                    f = b.tmp('x')
                    b.emit(f'{f} = fpext half {c} to float')
                k = b.k + 1
                b.k += 1
                lines = [f'%bits{k} = bitcast float {f} to i32', f'%field{k} = lshr i32 %bits{k}, 23',
                         f'%exp{k} = and i32 %field{k}, 255', f'%sub{k} = icmp eq i32 %exp{k}, 0',
                         f'%scaled{k} = fmul float {f}, 0x41F0000000000000', f'%y{k} = select i1 %sub{k}, float %scaled{k}, float {f}',
                         f'%ybits{k} = bitcast float %y{k} to i32', f'%yfield{k} = lshr i32 %ybits{k}, 23',
                         f'%yexp{k} = and i32 %yfield{k}, 255', f'%bias{k} = select i1 %sub{k}, i32 158, i32 126',
                         f'%e{k} = sub i32 %yexp{k}, %bias{k}', f'%mbits0{k} = and i32 %ybits{k}, -2139095041',
                         f'%mbits{k} = or i32 %mbits0{k}, 1056964608', f'%m{k} = bitcast i32 %mbits{k} to float',
                         f'%abs{k} = and i32 %bits{k}, 2147483647', f'%zero{k} = icmp eq i32 %abs{k}, 0',
                         f'%special{k} = icmp eq i32 %exp{k}, 255', f'%pass{k} = or i1 %zero{k}, %special{k}',
                         f'%mo{k} = select i1 %pass{k}, float {f}, float %m{k}', f'%eo{k} = select i1 %pass{k}, i32 0, i32 %e{k}']
                for l in lines:
                    b.emit(l)
                mo = f'%mo{k}'
                if t.scalar == 'half':
                    mo = b.tmp('mh')
                    b.emit(f'{mo} = fptrunc float %mo{k} to half')
                ms.append(mo)
                es.append(f'%eo{k}')
            mv = b.vector(t, ms)
            ev = b.vector(T('s_i32', n), es)
            b.emit(f'store {it} {ev}, {it}* %exp')
            b.emit(f'ret {t.ll} {mv}')
            name = f'air_frexp_{t.suffix}'
            out[name] = function(t.ll, name, f'{t.ll} %x, {it}* nocapture %exp', b, [], 'alwaysinline nounwind')
            # ilogb: the unbiased exponent; 0 gives FP_ILOGB0 (INT_MIN), infinity INT_MAX, NaN FP_ILOGBNAN (INT_MIN)
            b = Body()
            rs = []
            for c in b.comps(t, '%x'):
                f = c
                if t.scalar == 'half':
                    f = b.tmp('x')
                    b.emit(f'{f} = fpext half {c} to float')
                k = b.k + 1
                b.k += 1
                lines = [f'%bits{k} = bitcast float {f} to i32', f'%abs{k} = and i32 %bits{k}, 2147483647',
                         f'%field{k} = lshr i32 %abs{k}, 23', f'%sub{k} = icmp eq i32 %field{k}, 0',
                         f'%scaled{k} = fmul float {f}, 0x41F0000000000000', f'%y{k} = select i1 %sub{k}, float %scaled{k}, float {f}',
                         f'%ybits{k} = bitcast float %y{k} to i32', f'%yabs{k} = and i32 %ybits{k}, 2147483647',
                         f'%yfield{k} = lshr i32 %yabs{k}, 23', f'%bias{k} = select i1 %sub{k}, i32 159, i32 127',
                         f'%e{k} = sub i32 %yfield{k}, %bias{k}', f'%zero{k} = icmp eq i32 %abs{k}, 0',
                         f'%inf{k} = icmp eq i32 %abs{k}, 2139095040', f'%nan{k} = icmp ugt i32 %abs{k}, 2139095040',
                         f'%r0{k} = select i1 %inf{k}, i32 2147483647, i32 %e{k}', f'%zn{k} = or i1 %zero{k}, %nan{k}',
                         f'%r{k} = select i1 %zn{k}, i32 -2147483648, i32 %r0{k}']
                for l in lines:
                    b.emit(l)
                rs.append(f'%r{k}')
            b.emit(f'ret {it} {b.vector(T("s_i32", n), rs)}')
            name = f'air_ilogb_{t.suffix}'
            out[name] = function(it, name, f'{t.ll} %x', b, [], 'alwaysinline nounwind')
    # interleave(<2 x iN>): bit i of the first element to bit 2i, of the second to 2i+1 (MSL 6.6)
    for bits in (8, 16, 32):
        wide = 2 * bits
        b = Body()
        parts = []
        for idx in (0, 1):
            e = b.tmp('e')
            b.emit(f'{e} = extractelement <2 x i{bits}> %v, i32 {idx}')
            z = b.tmp('z')
            b.emit(f'{z} = zext i{bits} {e} to i{wide}')
            cur = z
            for s, m in spread_masks(wide):
                sh, o, a = b.tmp('sh'), b.tmp('o'), b.tmp('a')
                b.emit(f'{sh} = shl i{wide} {cur}, {s}')
                b.emit(f'{o} = or i{wide} {cur}, {sh}')
                b.emit(f'{a} = and i{wide} {o}, {m}')
                cur = a
            parts.append(cur)
        b.emit(f'%odd = shl i{wide} {parts[1]}, 1')
        b.emit(f'%r = or i{wide} {parts[0]}, %odd')
        b.emit(f'ret i{wide} %r')
        name = f'air_interleave_i{wide}'
        out[name] = function(f'i{wide}', name, f'<2 x i{bits}> %v', b, [], 'alwaysinline nounwind')
        b = Body()
        halves = []
        steps = spread_masks(wide)                       # (shift, mask) from the widest shift down
        compact = list(zip([sh for sh, _ in reversed(steps)], [m for _, m in reversed(steps)][1:] + [(1 << bits) - 1]))
        for idx in (0, 1):
            cur = '%v'
            if idx:
                cur = b.tmp('s')
                b.emit(f'{cur} = lshr i{wide} %v, 1')
            a = b.tmp('a')
            b.emit(f'{a} = and i{wide} {cur}, {steps[-1][1]}')
            cur = a
            for sh_by, m in compact:                     # (x | x >> s) & mask, s = 1, 2, 4 ...
                sh, o, a = b.tmp('sh'), b.tmp('o'), b.tmp('a')
                b.emit(f'{sh} = lshr i{wide} {cur}, {sh_by}')
                b.emit(f'{o} = or i{wide} {cur}, {sh}')
                b.emit(f'{a} = and i{wide} {o}, {m}')
                cur = a
            t = b.tmp('t')
            b.emit(f'{t} = trunc i{wide} {cur} to i{bits}')
            halves.append(t)
        b.emit(f'%h0 = insertelement <2 x i{bits}> undef, i{bits} {halves[0]}, i32 0')
        b.emit(f'%h1 = insertelement <2 x i{bits}> %h0, i{bits} {halves[1]}, i32 1')
        b.emit(f'ret <2 x i{bits}> %h1')
        name = f'air_deinterleave_i{wide}'
        out[name] = function(f'<2 x i{bits}>', name, f'i{wide} %v', b, [], 'alwaysinline nounwind')
    return out


LOCAL_ID = 'declare i32 @llvm.igil.get.local.id(i32) nounwind readnone'
LOCAL_SIZE = 'declare i32 @llvm.igil.get.local.size(i32) nounwind readnone'
GROUP_ID = 'declare i32 @llvm.igil.get.group.id(i32) nounwind readnone'


def positions():
    """Thread positions in function form (27's toolchain calls these where a kernel's position attributes reach
    another function): air.get_{local_size,group_id}.i16(i16 dim), and the no-operand thread_index_in_simdgroup,
    simdgroup_index_in_threadgroup, simdgroups_per_threadgroup, local_linear_id (i16, i32) and simdgroup_size.i32.
    The Intel intrinsics OCLP's blocks use (air_get_sub_group_id, air_get_num_sub_groups): a dimension other than
    0-2 gives 1 for a size and 0 for a position, as OCLP's i32 blocks do."""
    out = {}
    for name, intrinsic, default in (('local_size', 'local.size', 1), ('group_id', 'group.id', 0)):
        b = Body()
        b.emit('%d = zext i16 %dim to i32')
        b.emit(f'%x = call i32 @llvm.igil.get.{intrinsic}(i32 0)')
        b.emit(f'%y = call i32 @llvm.igil.get.{intrinsic}(i32 1)')
        b.emit(f'%z = call i32 @llvm.igil.get.{intrinsic}(i32 2)')
        b.emit('%is0 = icmp eq i32 %d, 0')
        b.emit('%is1 = icmp eq i32 %d, 1')
        b.emit('%is2 = icmp eq i32 %d, 2')
        b.emit(f'%v2 = select i1 %is2, i32 %z, i32 {default}')
        b.emit('%v1 = select i1 %is1, i32 %y, i32 %v2')
        b.emit('%v0 = select i1 %is0, i32 %x, i32 %v1')
        b.emit('%r = trunc i32 %v0 to i16')
        b.emit('ret i16 %r')
        sym = f'air_get_{name}_i16'
        out[sym] = function('i16', sym, 'i16 %dim', b, [LOCAL_SIZE if intrinsic == 'local.size' else GROUP_ID],
                            'alwaysinline nounwind')
    linear = ['%lx = call i32 @llvm.igil.get.local.id(i32 0)', '%ly = call i32 @llvm.igil.get.local.id(i32 1)',
              '%lz = call i32 @llvm.igil.get.local.id(i32 2)', '%sx = call i32 @llvm.igil.get.local.size(i32 0)',
              '%sy = call i32 @llvm.igil.get.local.size(i32 1)', '%sz = call i32 @llvm.igil.get.local.size(i32 2)',
              '%zy = mul i32 %lz, %sy', '%zyy = add i32 %zy, %ly', '%row = mul i32 %zyy, %sx', '%linear = add i32 %row, %lx']
    bodies = {
        'thread_index_in_simdgroup': (['%v = call i32 @llvm.igil.get.simd.id()'], [LANE]),
        'simdgroup_size': (['%v = call i32 @llvm.igil.get.simd.size()'], [SIZE]),
        'local_linear_id': (linear + ['%v = add i32 %linear, 0'], [LOCAL_ID, LOCAL_SIZE]),
        'simdgroup_index_in_threadgroup': (linear + ['%w = call i32 @llvm.igil.get.simd.size()', '%v = udiv i32 %linear, %w'],
                                           [LOCAL_ID, LOCAL_SIZE, SIZE]),
        'simdgroups_per_threadgroup': (['%sx = call i32 @llvm.igil.get.local.size(i32 0)',
                                        '%sy = call i32 @llvm.igil.get.local.size(i32 1)',
                                        '%sz = call i32 @llvm.igil.get.local.size(i32 2)', '%xy = mul i32 %sx, %sy',
                                        '%n = mul i32 %xy, %sz', '%w = call i32 @llvm.igil.get.simd.size()',
                                        '%w1 = add i32 %w, -1', '%up = add i32 %n, %w1', '%v = udiv i32 %up, %w'],
                                       [LOCAL_SIZE, SIZE]),
    }
    for name, (lines, decls) in bodies.items():
        for bits in (16, 32):
            sym = f'air_get_{name}_i{bits}'
            if sym == 'air_get_simdgroup_size_i16':
                continue  # masks()
            b = Body()
            for l in lines:
                b.emit(l)
            if bits == 16:
                b.emit('%r = trunc i32 %v to i16')
                b.emit('ret i16 %r')
            else:
                b.emit('ret i32 %v')
            out[sym] = function(f'i{bits}', sym, '', b, decls, 'alwaysinline nounwind')
    return out


def bits64():
    """extract_bits and insert_bits on 64-bit integers, as OCLP's 8- to 32-bit blocks: a count of 64 is the whole value,
    0 gives 0 (extract) or the base (insert), the offset and count are taken modulo 64; signed extract sign-extends."""
    out = {}
    for sign in ('u', 's'):
        b = Body()
        for l in ['%off = and i32 %offset, 63', '%off64 = zext i32 %off to i64', '%shifted = lshr i64 %value, %off64',
                  '%cnt = and i32 %bits, 63', '%cnt64 = zext i32 %cnt to i64', '%one = shl i64 1, %cnt64',
                  '%mask = add i64 %one, -1', '%field = and i64 %shifted, %mask']:
            b.emit(l)
        if sign == 's':  # sign-extend from bit count-1: shift left then arithmetic right by 64 - count
            for l in ['%left = sub i64 64, %cnt64', '%leftm = and i64 %left, 63', '%up = shl i64 %field, %leftm',
                      '%ext = ashr i64 %up, %leftm']:
                b.emit(l)
            last = '%ext'
        else:
            last = '%field'
        for l in ['%all = icmp eq i32 %bits, 64', '%none = icmp eq i32 %cnt, 0',
                  f'%r0 = select i1 %none, i64 0, i64 {last}', '%r = select i1 %all, i64 %value, i64 %r0', 'ret i64 %r']:
            b.emit(l)
        sym = f'air_extract_bits_{sign}_i64'
        out[sym] = function('i64', sym, 'i64 %value, i32 %offset, i32 %bits', b, [], 'alwaysinline nounwind readnone')
        b = Body()
        for l in ['%off = and i32 %offset, 63', '%off64 = zext i32 %off to i64', '%cnt = and i32 %bits, 63',
                  '%cnt64 = zext i32 %cnt to i64', '%one = shl i64 1, %cnt64', '%low = add i64 %one, -1',
                  '%mask = shl i64 %low, %off64', '%keep = xor i64 %mask, -1', '%kept = and i64 %base, %keep',
                  '%moved = shl i64 %insert, %off64', '%put = and i64 %moved, %mask', '%r0 = or i64 %kept, %put',
                  '%all = icmp eq i32 %bits, 64', '%r = select i1 %all, i64 %insert, i64 %r0', 'ret i64 %r']:
            b.emit(l)
        sym = f'air_insert_bits_{sign}_i64'
        out[sym] = function('i64', sym, 'i64 %base, i64 %insert, i32 %offset, i32 %bits', b, [],
                            'alwaysinline nounwind readnone')
    return out


def packed_floats():
    """unpack.unorm.rg11b10f and unpack.unorm.rgb9e5 (MSL's rg11b10f and rgb9e5 pixel types), as float3 and half3:
    R in the low bits. An unsigned 11- or 10-bit float has a 5-bit exponent (bias 15) and a 6- or 5-bit mantissa
    (exponent 0: subnormal, 31: infinity or NaN); rgb9e5 is three 9-bit mantissas with a shared 5-bit exponent:
    m * 2^(e - 24). Every value is exact in float and in half."""
    out = {}
    for fmt in ('rg11b10f', 'rgb9e5'):
        for scalar in ('float', 'half'):
            b = Body()
            comps = []
            if fmt == 'rgb9e5':
                b.emit('%e = lshr i32 %v, 27')
                b.emit('%sexp = add i32 %e, 103')
                b.emit('%sbits = shl i32 %sexp, 23')
                b.emit('%scale = bitcast i32 %sbits to float')
                for k, shift in enumerate((0, 9, 18)):
                    b.emit(f'%s{k} = lshr i32 %v, {shift}')
                    b.emit(f'%m{k} = and i32 %s{k}, 511')
                    b.emit(f'%mf{k} = uitofp i32 %m{k} to float')
                    b.emit(f'%c{k} = fmul float %mf{k}, %scale')
                    comps.append(f'%c{k}')
            else:
                for k, (shift, mbits) in enumerate(((0, 6), (11, 6), (22, 5))):
                    sub = {6: '0x3EB0000000000000', 5: '0x3EC0000000000000'}[mbits]  # 2^-20, 2^-19
                    for l in [f'%s{k} = lshr i32 %v, {shift}', f'%m{k} = and i32 %s{k}, {(1 << mbits) - 1}',
                              f'%x{k} = lshr i32 %s{k}, {mbits}', f'%e{k} = and i32 %x{k}, 31',
                              f'%mf{k} = uitofp i32 %m{k} to float', f'%dn{k} = fmul float %mf{k}, {sub}',
                              f'%be{k} = add i32 %e{k}, 112', f'%bes{k} = shl i32 %be{k}, 23', f'%bm{k} = shl i32 %m{k}, {23 - mbits}',
                              f'%nb{k} = or i32 %bes{k}, %bm{k}', f'%nm{k} = bitcast i32 %nb{k} to float',
                              f'%ib{k} = or i32 %bm{k}, 2139095040', f'%inf{k} = bitcast i32 %ib{k} to float',
                              f'%isd{k} = icmp eq i32 %e{k}, 0', f'%isi{k} = icmp eq i32 %e{k}, 31',
                              f'%y{k} = select i1 %isi{k}, float %inf{k}, float %nm{k}',
                              f'%c{k} = select i1 %isd{k}, float %dn{k}, float %y{k}']:
                        b.emit(l)
                    comps.append(f'%c{k}')
            if scalar == 'half':
                for k in range(3):
                    b.emit(f'%h{k} = fptrunc float {comps[k]} to half')
                comps = [f'%h{k}' for k in range(3)]
            vec = 'undef'
            for k in range(3):
                b.emit(f'%v3_{k} = insertelement <3 x {scalar}> {vec}, {scalar} {comps[k]}, i32 {k}')
                vec = f'%v3_{k}'
            b.emit(f'ret <3 x {scalar}> {vec}')
            sym = f'air_unpack_unorm_{fmt}_v3f{32 if scalar == "float" else 16}'
            out[sym] = function(f'<3 x {scalar}>', sym, 'i32 %v', b, [], 'alwaysinline nounwind readnone')
    return out


def spread_masks(wide):
    """(shift, mask) steps that spread the low WIDE/2 bits to the even bits (the classic Morton masks)."""
    steps, s = [], wide // 4
    while s >= 1:
        mask = 0
        for i in range(wide):
            if (i // s) % 2 == 0:
                mask |= 1 << i
        steps.append((s, mask))
        s //= 2
    return [(s, m if m < (1 << (wide - 1)) else m - (1 << wide)) for s, m in steps]


def atomics():
    out = {}
    for space, asp, sfx in (('global', 1, 'global'), ('local', 3, 'local')):
        ptr = f'float addrspace({asp})*'
        iptr = f'i32 addrspace({asp})*'
        cas = f'declare i32 @llvm.igil.atom.cmpxchgi32.{sfx}(i32, {iptr}, i32, i32) nounwind'
        for op in ('add', 'sub'):
            name = f'air_atomic_{space}_{op}_f32'
            b = Body()
            b.label('entry')
            b.emit(f'%iobj = bitcast {ptr} %object to {iptr}')
            b.emit(f'%start = load volatile i32, {iptr} %iobj')
            b.emit('br label %loop')
            b.label('loop')
            b.emit('%old = phi i32 [ %start, %entry ], [ %seen, %loop ]')
            b.emit('%oldf = bitcast i32 %old to float')
            b.emit(f'%newf = {"fadd" if op == "add" else "fsub"} float %oldf, %operand')
            b.emit('%new = bitcast float %newf to i32')
            b.emit(f'%seen = call i32 @llvm.igil.atom.cmpxchgi32.{sfx}(i32 0, {iptr} %iobj, i32 %old, i32 %new)')
            b.emit('%done = icmp eq i32 %seen, %old')
            b.emit('br i1 %done, label %exit, label %loop')
            b.label('exit')
            b.emit('ret float %oldf')
            out[name] = function('float', name, f'{ptr} %object, float %operand, i32 %order, i32 %scope, i1 zeroext %isVolatile',
                                 b, [cas], 'alwaysinline nounwind')
        name = f'air_atomic_{space}_load_f32'
        out[name] = function('float', name, f'{ptr} %object, i32 %order, i32 %scope, i1 zeroext %isVolatile', _body([
            f'%v = load volatile float, {ptr} %object', 'ret float %v']), [], 'alwaysinline nounwind')
        name = f'air_atomic_{space}_store_f32'
        out[name] = function('void', name, f'{ptr} %object, float %desired, i32 %order, i32 %scope, i1 zeroext %isVolatile',
                             _body([f'store volatile float %desired, {ptr} %object', 'ret void']), [], 'alwaysinline nounwind')
        for who in ('one', 'all'):
            for ty, lt in (('i32', 'i32'), ('f32', 'float')):
                name = f'air_atomic_{space}_notify_{who}_simdgroup_{ty}'
                out[name] = function('void', name, f'{lt} addrspace({asp})* %object, i1 zeroext %isVolatile',
                                     _body(['ret void']), [], 'alwaysinline nounwind')
    return out


# calculate_{clamped,unclamped}_lod: AIR's struct name, coordinate width, and the resinfo surface code (the runtime's
# get_width blocks: 2d 1, 3d 2, 2d_array 5, cube 6, cube_array 7; depth shapes the same). The HD 4000 backend has no
# LOD query (the runtime's compute_lod blocks call __builtin_igil_query_lod_*, which it cannot link), so the LOD is
# computed as the sampler does for isotropic filtering: lod = log2(rho), rho = max(|dP/dx * size|, |dP/dy * size|)
# from the fragment derivatives and the level-0 size. Cube shapes scale the 3-component direction's derivative by
# size / (2 |major axis|) (the face's own derivative without the major axis' change). Clamped: to [0, levels - 1]
# (the sampler's own min/max LOD clamp is not applied). Fragment functions only, as in Metal.
LOD_SHAPES = {
    'texture_2d': ('_texture_2d_t', 2, 1), 'texture_2d_array': ('_texture_2d_array_t', 2, 5),
    'texture_3d': ('_texture_3d_t', 3, 2), 'texture_cube': ('_texture_cube_t', 3, 6),
    'texture_cube_array': ('_texture_cube_array_t', 3, 7), 'depth_2d': ('_depth_2d_t', 2, 1),
    'depth_2d_array': ('_depth_2d_array_t', 2, 5), 'depth_cube': ('_depth_cube_t', 3, 6),
    'depth_cube_array': ('_depth_cube_array_t', 3, 7),
}


def lods():
    out = {}
    for shape, (st, n, code) in LOD_SHAPES.items():
        cube = code in (6, 7)
        for which in ('clamped', 'unclamped'):
            name = f'air_calculate_{which}_lod_{shape}'
            b = Body()
            b.emit(f'%image = bitcast %struct.{st} addrspace(1)* %texture to %struct._texture_t addrspace(1)*')
            b.emit(f'%info = call <4 x i32> @llvm.igil.resinfo.(%struct._texture_t addrspace(1)* %image, i32 0, i32 {code}, i32 %access)')
            if n == 2:
                b.emit('%dx = call <2 x float> @llvm.igil.dfdx.v2f32(<2 x float> %coord)')
                b.emit('%dy = call <2 x float> @llvm.igil.dfdy.v2f32(<2 x float> %coord)')
                vt, comps = '<2 x float>', 2
            else:
                b.emit('%c4 = shufflevector <3 x float> %coord, <3 x float> undef, <4 x i32> <i32 0, i32 1, i32 2, i32 undef>')
                b.emit('%c = insertelement <4 x float> %c4, float 0.000000e+00, i32 3')
                b.emit('%dx = call <4 x float> @llvm.igil.dfdx.v4f32(<4 x float> %c)')
                b.emit('%dy = call <4 x float> @llvm.igil.dfdy.v4f32(<4 x float> %c)')
                vt, comps = '<4 x float>', 3
            sizes = []
            for i in range(comps):
                src = 0 if cube else i                    # a cube face is square: width for every component
                b.emit(f'%n{i} = extractelement <4 x i32> %info, i32 {src}')
                b.emit(f'%size{i} = uitofp i32 %n{i} to float')
                sizes.append(f'%size{i}')
            for d in ('dx', 'dy'):
                acc = None
                for i in range(comps):
                    b.emit(f'%{d}{i} = extractelement {vt} %{d}, i32 {i}')
                    if not cube:
                        b.emit(f'%{d}s{i} = fmul float %{d}{i}, {sizes[i]}')
                    else:
                        b.emit(f'%{d}s{i} = fadd float %{d}{i}, 0.000000e+00')
                    b.emit(f'%{d}q{i} = fmul float %{d}s{i}, %{d}s{i}')
                    if acc is None:
                        acc = f'%{d}q{i}'
                    else:
                        b.emit(f'%{d}a{i} = fadd float {acc}, %{d}q{i}')
                        acc = f'%{d}a{i}'
                b.emit(f'%{d}len2 = fadd float {acc}, 0.000000e+00')
            b.emit('%xbig = fcmp ogt float %dxlen2, %dylen2')
            b.emit('%rho2 = select i1 %xbig, float %dxlen2, float %dylen2')
            if cube:  # rho = |dP| * size / (2 |major axis|): rho^2 = |dP|^2 * (size / (2 ma))^2
                for i in range(3):
                    b.emit(f'%p{i} = extractelement <3 x float> %coord, i32 {i}')
                    b.emit(f'%pn{i} = fsub float 0.000000e+00, %p{i}')
                    b.emit(f'%pneg{i} = fcmp olt float %p{i}, 0.000000e+00')
                    b.emit(f'%pa{i} = select i1 %pneg{i}, float %pn{i}, float %p{i}')
                b.emit('%m01c = fcmp ogt float %pa0, %pa1')
                b.emit('%m01 = select i1 %m01c, float %pa0, float %pa1')
                b.emit('%mac = fcmp ogt float %m01, %pa2')
                b.emit('%ma = select i1 %mac, float %m01, float %pa2')
                b.emit('%twoma = fmul float %ma, 2.000000e+00')
                b.emit('%k = fdiv float %size0, %twoma')
                b.emit('%k2 = fmul float %k, %k')
                b.emit('%rho2s = fmul float %rho2, %k2')
                rho2 = '%rho2s'
            else:
                rho2 = '%rho2'
            b.emit(f'%log = call float @llvm.igil.native.log2f(float {rho2})')
            b.emit('%lod = fmul float %log, 5.000000e-01')
            if which == 'clamped':
                b.emit('%levels = extractelement <4 x i32> %info, i32 3')
                b.emit('%top = sub i32 %levels, 1')
                b.emit('%topf = uitofp i32 %top to float')
                b.emit('%low = fcmp olt float %lod, 0.000000e+00')
                b.emit('%atleast = select i1 %low, float 0.000000e+00, float %lod')
                b.emit('%high = fcmp ogt float %atleast, %topf')
                b.emit('%r = select i1 %high, float %topf, float %atleast')
            else:
                b.emit('%r = fadd float %lod, 0.000000e+00')
            b.emit('ret float %r')
            decls = ['declare <4 x i32> @llvm.igil.resinfo.(%struct._texture_t addrspace(1)*, i32, i32, i32) nounwind',
                     'declare float @llvm.igil.native.log2f(float) nounwind readnone']
            for d in ('dfdx', 'dfdy'):
                decls.append(f'declare {vt} @llvm.igil.{d}.{"v2f32" if n == 2 else "v4f32"}({vt}) nounwind readnone')
            text = function('float', name, f'%struct.{st} addrspace(1)* %texture, %struct._sampler_t addrspace(2)* %sampler, '
                            f'<{n} x float> %coord, i32 %access', b, decls, 'alwaysinline nounwind')
            types = sorted({f'%struct.{st} = type opaque', '%struct._sampler_t = type opaque', '%struct._texture_t = type opaque'})
            out[name] = text.replace(TRIPLE, TRIPLE + '\n'.join(types) + '\n', 1)
    return out


# simdgroup_matrix 8x8 (MSL 6.7): the value 27's AIR passes is the whole matrix (<64 x T>, row-major); here every
# lane holds all of it, the same in every lane of the SIMD-group. load and store address element (r, c) at
# (origin.x + c) * stride.x + (origin.y + r) * stride.y (27 writes a transposed access as swapped strides and
# origin); multiply_accumulate is the 512 multiply-adds of a * b + c in that order per element. thread_elements()
# (an element of the value by index) has another meaning on Apple GPUs; the stand-in refuses modules that use it.
def simdgroup_matrices():
    out = {}
    for sc, sfx in (('float', 'f32'), ('half', 'f16')):
        vt = f'<64 x {sc}>'
        zero = '0.000000e+00' if sc == 'float' else '0xH0000'
        name = f'air_simdgroup_matrix_8x8_init_diag_v64{sfx}_{sfx}'
        b = Body()
        cur = 'zeroinitializer'
        for i in range(8):
            v = b.tmp('d')
            b.emit(f'{v} = insertelement {vt} {cur}, {sc} %x, i32 {i * 9}')
            cur = v
        b.emit(f'ret {vt} {cur}')
        out[name] = function(vt, name, f'{sc} %x', b, [], 'alwaysinline nounwind')
        name = f'air_simdgroup_matrix_8x8_init_filled_v64{sfx}_{sfx}'
        b = Body()
        b.emit(f'%one = insertelement <1 x {sc}> undef, {sc} %x, i32 0')
        b.emit(f'%all = shufflevector <1 x {sc}> %one, <1 x {sc}> undef, <64 x i32> zeroinitializer')
        b.emit(f'ret {vt} %all')
        out[name] = function(vt, name, f'{sc} %x', b, [], 'alwaysinline nounwind')
        for asp in (1, 3):
            pt = f'{sc} addrspace({asp})*'
            for op in ('load', 'store'):
                name = f'air_simdgroup_matrix_8x8_{op}_v64{sfx}_p{asp}{sfx}'
                b = Body()
                b.emit('%sx = extractelement <2 x i64> %stride, i32 0')
                b.emit('%sy = extractelement <2 x i64> %stride, i32 1')
                b.emit('%ox = extractelement <2 x i64> %origin, i32 0')
                b.emit('%oy = extractelement <2 x i64> %origin, i32 1')
                cur = 'undef'
                for r in range(8):
                    b.emit(f'%ry{r} = add i64 %oy, {r}')
                    b.emit(f'%rowoff{r} = mul i64 %ry{r}, %sy')
                    for c in range(8):
                        e = r * 8 + c
                        b.emit(f'%cx{e} = add i64 %ox, {c}')
                        b.emit(f'%coff{e} = mul i64 %cx{e}, %sx')
                        b.emit(f'%off{e} = add i64 %rowoff{r}, %coff{e}')
                        b.emit(f'%p{e} = getelementptr {sc}, {pt} %base, i64 %off{e}')
                        if op == 'load':
                            b.emit(f'%v{e} = load {sc}, {pt} %p{e}')
                            b.emit(f'%m{e} = insertelement {vt} {cur}, {sc} %v{e}, i32 {e}')
                            cur = f'%m{e}'
                        else:
                            b.emit(f'%v{e} = extractelement {vt} %matrix, i32 {e}')
                            b.emit(f'store {sc} %v{e}, {pt} %p{e}')
                if op == 'load':
                    b.emit(f'ret {vt} {cur}')
                    out[name] = function(vt, name, f'{pt} %base, <2 x i64> %extent, <2 x i64> %stride, <2 x i64> %origin', b,
                                         [], 'alwaysinline nounwind')
                else:
                    b.emit('ret void')
                    out[name] = function('void', name, f'{vt} %matrix, {pt} %base, <2 x i64> %extent, <2 x i64> %stride, '
                                         '<2 x i64> %origin', b, [], 'alwaysinline nounwind')
        name = f'air_simdgroup_matrix_8x8_multiply_accumulate_v64{sfx}_v64{sfx}_v64{sfx}_v64{sfx}'
        b = Body()
        cur = 'undef'
        for r in range(8):
            for k in range(8):
                b.emit(f'%a{r}_{k} = extractelement {vt} %a, i32 {r * 8 + k}')
        for k in range(8):
            for c in range(8):
                b.emit(f'%b{k}_{c} = extractelement {vt} %b, i32 {k * 8 + c}')
        for r in range(8):
            for c in range(8):
                acc = f'%c{r}_{c}'
                b.emit(f'{acc} = extractelement {vt} %c, i32 {r * 8 + c}')
                for k in range(8):
                    m, s = f'%p{r}_{c}_{k}', f'%s{r}_{c}_{k}'
                    b.emit(f'{m} = fmul {sc} %a{r}_{k}, %b{k}_{c}')
                    b.emit(f'{s} = fadd {sc} {acc}, {m}')
                    acc = s
                v = f'%o{r}_{c}'
                b.emit(f'{v} = insertelement {vt} {cur}, {sc} {acc}, i32 {r * 8 + c}')
                cur = v
        b.emit(f'ret {vt} {cur}')
        out[name] = function(vt, name, f'{vt} %a, {vt} %b, {vt} %c', b, [], 'alwaysinline nounwind')
    return out


def sources(existing=()):
    """{symbol: IR text} of every family, without the symbols in EXISTING and OCLP's own."""
    out = {}
    for t in types():
        for scope in ('simd', 'quad'):
            for op in ('sum', 'product', 'min', 'max'):
                out.update([scan(scope, op, t)])
            if not t.float:
                for op in ('and', 'or', 'xor'):
                    out.update([scan(scope, op, t)])
            for prefix in ('inclusive', 'exclusive'):
                for op in ('sum', 'product'):
                    out.update([scan(scope, op, t, prefix)])
            out.update(fills(scope, t))
            out.update([broadcast_first(scope, t)])
        out.update(quad_shuffles(t))
        out.update(simd_rotates(t))
    out.update(masks())
    out.update(math())
    out.update(atomics())
    out.update(lods())
    out.update(simdgroup_matrices())
    out.update(positions())
    out.update(bits64())
    out.update(packed_floats())
    skip = set(existing)
    oclp = re.compile(r'air_(%s)_(?:[us]_)?v?\d*[fi]\d+$' % '|'.join(OCLP_FAMILIES))
    return {k: v for k, v in sorted(out.items()) if k not in skip and not oclp.match(k)}
