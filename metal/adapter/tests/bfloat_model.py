"""A CPU model of MSL's bfloat for frontend27_bfloat.m's kernels, independent of any GPU compiler: exact arithmetic in
Python (fractions), rounded once to bfloat (8 significant bits, round to nearest, ties to even; overflow to infinity),
results that are bfloat subnormals flushed to a zero of their sign when the module disables denormals
(air.compile.denorms_disable: 27's frontend writes it for every MSL compile), likewise subnormal operands of
arithmetic read as zero; a conversion to float is exact.
A NaN matches any NaN.
    python3.14 -I bfloat_model.py OUTDIR [--keep-denormals]   one line per kernel: NAME: BAD of N differ; exit 1 if any
"""
from fractions import Fraction
from pathlib import Path
import struct
import sys

EMIN = -126            # bfloat's (and float's) smallest normal exponent


def bf_value(b):
    """Exact value of bfloat bits B: a Fraction, or 'nan', '+inf', '-inf'."""
    s, e, m = b >> 15, (b >> 7) & 0xff, b & 0x7f
    if e == 0xff:
        return 'nan' if m else ('-inf' if s else '+inf')
    v = Fraction(m, 128) * Fraction(2) ** EMIN if e == 0 else (1 + Fraction(m, 128)) * Fraction(2) ** (e - 127)
    return -v if s else v


def f32_value(u):
    s, e, m = u >> 31, (u >> 23) & 0xff, u & 0x7fffff
    if e == 0xff:
        return 'nan' if m else ('-inf' if s else '+inf')
    v = Fraction(m, 1 << 23) * Fraction(2) ** EMIN if e == 0 else (1 + Fraction(m, 1 << 23)) * Fraction(2) ** (e - 127)
    return -v if s else v


def is_subnormal_bf(b):
    return (b >> 7) & 0xff == 0 and b & 0x7f


def round_bf(v, sign_of_zero=0, flush=True):
    """Exact V (Fraction or special) -> bfloat bits, ties to even."""
    if v == 'nan':
        return 0x7fc0
    if v in ('+inf', '-inf'):
        return 0xff80 if v == '-inf' else 0x7f80
    if v == 0:
        return sign_of_zero << 15
    s = 1 if v < 0 else 0
    a = -v if s else v
    e = a.numerator.bit_length() - a.denominator.bit_length()       # 2**e <= a < 2**(e+2)
    if Fraction(2) ** e > a:
        e -= 1
    while Fraction(2) ** (e + 1) <= a:
        e += 1
    q = Fraction(2) ** (max(e, EMIN) - 7)                            # the unit in the last place
    n, r = divmod(a, q)
    n = int(n)
    if r > q / 2 or (r == q / 2 and n & 1):
        n += 1
    m = n * q
    if m >= Fraction(2) ** 128:
        return (s << 15) | 0x7f80
    if m < Fraction(2) ** EMIN:                                      # a subnormal (or 2**-126 exactly after rounding)
        if flush:
            return s << 15
        return (s << 15) | int(m / (Fraction(2) ** EMIN / 128))
    ee = m.numerator.bit_length() - m.denominator.bit_length()
    if Fraction(2) ** ee > m:
        ee -= 1
    while Fraction(2) ** (ee + 1) <= m:
        ee += 1
    mant = int((m / Fraction(2) ** ee - 1) * 128)
    return (s << 15) | ((ee + 127) << 7) | mant


def arith(x, y):
    """a * b + 0.25 in bfloat steps, as bf_arith (each step rounded)."""
    def special_mul(p, q):
        if 'nan' in (p, q):
            return 'nan'
        inf = [z for z in (p, q) if isinstance(z, str)]
        if inf:
            other = q if p in inf else p
            if other == 0:
                return 'nan'
            neg = (p in ('-inf',) or (not isinstance(p, str) and p < 0)) != (q in ('-inf',) or (not isinstance(q, str) and q < 0))
            return '-inf' if neg else '+inf'
        return p * q
    t = special_mul(x, y)
    sign0 = 0
    if t == 0 and not isinstance(t, str):
        sign0 = int((x < 0) != (y < 0))
    tb = round_bf(t, sign0)
    tv = bf_value(tb)
    if tv == 'nan':
        return 0x7fc0
    if isinstance(tv, str):
        return round_bf(tv)
    return round_bf(tv + Fraction(1, 4))


def compare(outdir, flush=True):
    d = Path(outdir)
    u16 = lambda p: struct.unpack(f'<{p.stat().st_size // 2}H', p.read_bytes())
    u32 = lambda p: struct.unpack(f'<{p.stat().st_size // 4}I', p.read_bytes())
    nan16 = lambda b: (b & 0x7fff) > 0x7f80
    res = {}
    def rd(b):  # an input read with denormals off
        return (b & 0x8000) if flush and is_subnormal_bf(b) else b
    # bf_round: float -> bfloat
    xs, ys = u32(d / 'bf_round.in0'), u16(d / 'bf_round.out')
    bad = 0
    for x, y in zip(xs, ys):
        v = f32_value(x)
        if flush and not isinstance(v, str) and v != 0 and abs(v) < Fraction(2) ** EMIN:
            v = Fraction(0)
        w = round_bf(v, x >> 31, flush)
        bad += not (nan16(w) and nan16(y)) and w != y
    res['bf_round'] = (bad, len(xs))
    # bf_widen: bfloat -> float, exact (a conversion and a store: a subnormal stays one)
    xs, ys = u16(d / 'bf_widen.in0'), u32(d / 'bf_widen.out')
    bad = 0
    for x, y in zip(xs, ys):
        w = x << 16
        bad += not ((x & 0x7fff) > 0x7f80 and (y & 0x7fffffff) > 0x7f800000) and w != y
    res['bf_widen'] = (bad, len(xs))
    # bf_arith
    a, b, ys = u16(d / 'bf_arith.in0'), u16(d / 'bf_arith.in1'), u16(d / 'bf_arith.out')
    bad = 0
    for x, z, y in zip(a, b, ys):
        w = arith(bf_value(rd(x)), bf_value(rd(z)))
        bad += not (nan16(w) and nan16(y)) and w != y
    res['bf_arith'] = (bad, len(ys))
    # bf_vec: v * 1.5
    xs, ys = u16(d / 'bf_vec.in0'), u16(d / 'bf_vec.out')
    bad = 0
    for x, y in zip(xs, ys):
        v = bf_value(rd(x))
        if v == 'nan':
            w = 0x7fc0
        elif isinstance(v, str):
            w = round_bf(v)
        else:
            w = round_bf(v * Fraction(3, 2), x >> 15)
        bad += not (nan16(w) and nan16(y)) and w != y
    res['bf_vec'] = (bad, len(xs))
    return res


if __name__ == '__main__':
    r = compare(sys.argv[1], flush='--keep-denormals' not in sys.argv)
    for k, (bad, n) in r.items():
        print(f'{k}: {bad} of {n} differ')
    sys.exit(1 if any(b for b, _ in r.values()) else 0)
