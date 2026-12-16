"""air_runtime's IR, executed on the CPU: each helper is compiled with the Intel intrinsics replaced by a lane model,
called once per active lane of simulated SIMD-groups (widths 8, 16, 32, sparse masks), and compared with a C model of
the Metal function. Needs Xcode (clang)."""
from pathlib import Path
import re
import shutil
import subprocess
import tempfile
import unittest

import air_runtime
import collective_runtime

CTY = {'float': 'float', 'half': '_Float16', 'i8': 'uint8_t', 'i16': 'uint16_t', 'i32': 'uint32_t'}
STY = {'i8': 'int8_t', 'i16': 'int16_t', 'i32': 'int32_t'}

PRELUDE = r'''#include <assert.h>
#include <math.h>
#include <stdbool.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
static unsigned lane, width, slots, call_k;
static int recording;  /* a pass that only records each lane's shuffled values (table) */
static uint32_t active;
static uint32_t table[32][32];
static unsigned long long checks;
uint32_t test_mask(void) { return active; }
uint32_t test_lane(void) { return lane; }
uint32_t test_size(void) { return width; }
static uint32_t lid[3], lsize[3] = {1, 1, 1}, gid[3];
uint32_t test_local_id(uint32_t d) { return d < 3 ? lid[d] : 0xdeadbeef; }
uint32_t test_local_size(uint32_t d) { return d < 3 ? lsize[d] : 0xdeadbeef; }
uint32_t test_group_id(uint32_t d) { return d < 3 ? gid[d] : 0xdeadbeef; }
uint32_t test_shuffle(uint32_t value, uint32_t source) {
  unsigned k = call_k++ % slots;
  if (recording) { table[lane][k] = value; return 0; }
  if (value != table[lane][k]) { fprintf(stderr, "lane %u slot %u: value %x, table %x\n", lane, k, value, table[lane][k]); abort(); }
  return source < width ? table[source][k] : 0xdeadbeef;
}
static uint32_t rnd(void) { static uint64_t s = 0x9e3779b97f4a7c15ull; s ^= s << 13; s ^= s >> 7; s ^= s << 17; return (uint32_t)s; }
static int on(unsigned l) { return l < width && ((active >> l) & 1); }
'''


# C bodies of the simdgroup_matrix tests (format with %; one 32-lane SIMD-group: the blocks need 32 lanes)
LS_TEST = r'''{
  %(c)s src[16 * 16], dst[16 * 16];
  width = 32; active = 0xffffffffu;
  for (unsigned it = 0; it < 300; it++) {
    for (unsigned i = 0; i < 256; i++) { src[i] = (%(c)s)%(gen)s; dst[i] = (%(c)s)-99.0f; }
    unsigned ox = rnd() %% 9, oy = rnd() %% 9, t = rnd() & 1;
    l2 ext = {8, 8}, st = t ? (l2){16, 1} : (l2){1, 16}, org = t ? (l2){oy, ox} : (l2){ox, oy};
    %(c)s x = (%(c)s)%(gen)s;
    for (lane = 0; lane < 32; lane++) {
      %(m)s a = %(load)s(src, ext, st, org), d = %(diag)s(x), f = %(fill)s(x);
      for (unsigned j = 0; j < 2; j++) {
        unsigned e = layout_[lane] + j, r = e / 8, cc = e %% 8;   /* MSL: element (r, cc); t: of the transposed source */
        %(c)s want = t ? src[(oy + cc) * 16 + ox + r] : src[(oy + r) * 16 + ox + cc];
        if (a[j] != want) { fprintf(stderr, "%(sc)s load t=%%u lane %%u (%%u,%%u)\n", t, lane, r, cc); abort(); }
        if (d[j] != (r == cc ? x : (%(c)s)0)) { fprintf(stderr, "%(sc)s init_diag lane %%u\n", lane); abort(); }
        if (f[j] != x) { fprintf(stderr, "%(sc)s init_filled lane %%u\n", lane); abort(); }
        checks += 3;
      }
      a[0] = a[0] + (%(c)s)1;            /* thread_elements()[0] += 1, then the matrix is stored */
      %(store)s(a, dst, ext, (l2){1, 16}, (l2){ox, oy});
    }
    for (unsigned i = 0; i < 256; i++) {
      unsigned y = i / 16, xx = i %% 16; int in = y >= oy && y < oy + 8 && xx >= ox && xx < ox + 8;
      %(c)s want = (%(c)s)-99.0f;
      if (in) {
        unsigned r = y - oy, cc = xx - ox, e = r * 8 + cc;
        want = t ? src[(oy + cc) * 16 + ox + r] : src[i];
        for (unsigned l = 0; l < 32; l++) if (layout_[l] == e) want = want + (%(c)s)1;
      }
      if (dst[i] != want) { fprintf(stderr, "%(sc)s store t=%%u %%u\n", t, i); abort(); }
      checks++;
    }
  }
}'''

MMA_TEST = r'''{
  width = 32; active = 0xffffffffu; slots = 24;
  for (unsigned it = 0; it < 120; it++) {
    %(ca)s A[64]; %(cb)s B[64]; %(cc)s C[64]; %(cd)s D[64];
    for (unsigned i = 0; i < 64; i++) { A[i] = (%(ca)s)%(ga)s; B[i] = (%(cb)s)%(gb)s; C[i] = (%(cc)s)%(gc)s; }
    if (it == 0) for (unsigned i = 0; i < 64; i++) { A[i] = (%(ca)s)(float)i; B[i] = (%(cb)s)(float)(i %% 9 == 0); C[i] = (%(cc)s)0; }
    for (unsigned i = 0; i < 64; i++) {
      unsigned r = i / 8, cc = i %% 8; float acc = (float)C[i];
      for (unsigned k = 0; k < 8; k++) %(step)s
      D[i] = (%(cd)s)acc;
    }
    %(ma)s fa[32]; %(mb)s fb[32]; %(mc)s fc[32];
    for (lane = 0; lane < 32; lane++) for (unsigned j = 0; j < 2; j++) {   /* thread_elements()[j] = ... */
      unsigned e = layout_[lane] + j; fa[lane][j] = A[e]; fb[lane][j] = B[e]; fc[lane][j] = C[e]; }
    recording = 1;   /* the lanes' shuffled values, then the run that reads them */
    for (lane = 0; lane < 32; lane++) { call_k = 0; (void)%(n)s(fa[lane], fb[lane], fc[lane]); }
    recording = 0;
    for (lane = 0; lane < 32; lane++) {
      call_k = 0; %(md)s got = %(n)s(fa[lane], fb[lane], fc[lane]);
      for (unsigned j = 0; j < 2; j++) {
        unsigned e = layout_[lane] + j;
        if (got[j] != D[e]) { fprintf(stderr, "%(n)s it %%u lane %%u element %%u: %%a, want %%a\n", it, lane, e, (double)got[j], (double)D[e]); abort(); }
        checks++;
      }
    }
  }
}'''

MIX_TEST = r'''{
  width = 32; active = 0xffffffffu; slots = 24;
  for (unsigned it = 0; it < 200; it++) {
    float A[64], B[64], D[64], out[64], elems[64]; for (unsigned i = 0; i < 64; i++) { A[i] = rf_(); B[i] = rf_(); }
    float x = rf_();
    for (unsigned i = 0; i < 64; i++) { unsigned r = i / 8, c = i %% 8; double s = r == c ? x : 0;
      for (unsigned k = 0; k < 8; k++) s += (double)A[r * 8 + k] * B[k * 8 + c]; D[i] = (float)s; }
    mf a[32], bm[32], cm[32];
    for (lane = 0; lane < 32; lane++) {
      a[lane] = %(load)s(A, (l2){8, 8}, (l2){1, 8}, (l2){0, 0}); cm[lane] = %(diag)s(x);
      bm[lane][0] = B[layout_[lane]]; bm[lane][1] = B[layout_[lane] + 1]; }
    recording = 1; for (lane = 0; lane < 32; lane++) { call_k = 0; (void)%(mma)s(a[lane], bm[lane], cm[lane]); }
    recording = 0;
    for (unsigned i = 0; i < 64; i++) out[i] = -99.0f;
    for (lane = 0; lane < 32; lane++) {
      call_k = 0; mf d = %(mma)s(a[lane], bm[lane], cm[lane]);
      elems[layout_[lane]] = d[0]; elems[layout_[lane] + 1] = d[1];
      %(store)s(d, out, (l2){8, 8}, (l2){1, 8}, (l2){0, 0});
    }
    for (unsigned i = 0; i < 64; i++) {
      if (fabs(elems[i] - D[i]) > 1e-4 * (1 + fabs(D[i])) || out[i] != elems[i]) { fprintf(stderr, "mix %%u: %%g %%g %%g\n", i, elems[i], out[i], D[i]); abort(); }
      checks++; }
  }
}'''


def scalar_of(t):
    return t.scalar


def bits_expr(t, cexpr):
    """C expression: the 32-bit pattern the helper shuffles for a scalar of type T."""
    if t.scalar == 'float':
        return f'({{ float _f = {cexpr}; uint32_t _u; memcpy(&_u, &_f, 4); _u; }})'
    if t.scalar == 'half':
        return f'({{ _Float16 _f = {cexpr}; uint16_t _u; memcpy(&_u, &_f, 2); (uint32_t)_u; }})'
    return f'(uint32_t)({CTY[t.scalar]})({cexpr})'


class Builder:
    def __init__(self, work):
        self.work, self.objects, self.decls, self.tests, self.added, self.wrapped = work, [], [], [], set(), {}

    def add(self, name, text):
        """Compile helper NAME for the host. The C test calls it through an IR wrapper that takes every scalar or
        vector by pointer (C and LLVM IR do not pass small half and integer vectors alike on the host)."""
        if name in self.added:
            return
        self.added.add(name)
        text = (text.replace('llvm.igil.active.channel.mask', 'test_mask').replace('llvm.igil.get.simd.id', 'test_lane')
                .replace('llvm.igil.get.simd.size', 'test_size').replace('llvm.igil.simd.shuffle', 'test_shuffle')
                .replace('llvm.igil.get.local.id', 'test_local_id').replace('llvm.igil.get.local.size', 'test_local_size')
                .replace('llvm.igil.get.group.id', 'test_group_id')
                .replace('llvm.igil.minf', 'fminf').replace('llvm.igil.maxf', 'fmaxf').replace(' readnone', ''))
        m = re.search(r'^define (.+?) @' + name + r'\((.*)\) [^(]*\{$', text, re.M)
        ret, params = m.group(1), [x.strip() for x in m.group(2).split(',') if x.strip()]
        text = text.replace(f'@{name}(', f'@ir_{name}(', 1)
        args, loads, wparams = [], [], []
        for i, prm in enumerate(params):
            ty = prm.rsplit(' %', 1)[0].replace(' nocapture', '').replace(' zeroext', '')
            if ty.endswith('*'):
                wparams.append(f'{ty} %a{i}')
                args.append(f'{ty} %a{i}')
            else:
                wparams.append(f'{ty}* %p{i}')
                loads.append(f'  %a{i} = load {ty}, {ty}* %p{i}')
                args.append(f'{ty} %a{i}')
        call = f'call {ret} @ir_{name}({", ".join(args)})'
        if ret == 'void':
            body = [*loads, f'  {call}', '  ret void']
        else:
            wparams.append(f'{ret}* %out')
            body = [*loads, f'  %r = {call}', f'  store {ret} %r, {ret}* %out', '  ret void']
        text += f'define void @w_{name}({", ".join(wparams)}) {{\n' + '\n'.join(body) + '\n}\n'
        self.wrapped[name] = (ret == 'void', ['* %a' in w for w in wparams[:len(params)]])  # passed as it is: a pointer
        path = self.work / (name + '.ll')
        path.write_text(text)
        obj = path.with_suffix('.o')
        subprocess.run(['xcrun', 'clang', '-O1', '-Wno-override-module', '-c', str(path), '-o', str(obj)],
                       check=True, capture_output=True)
        self.objects.append(str(obj))

    def c_decl(self, line):
        """extern R NAME(P...); for a wrapped helper -> a static C function of that signature calling w_NAME."""
        m = re.fullmatch(r'extern (.+?) (\w+)\((.*)\);', line)
        if not m or m.group(2) not in self.wrapped:
            return line
        ret, name, ps = m.group(1), m.group(2), [x.strip() for x in m.group(3).split(',') if x.strip() and x.strip() != 'void']
        void, ptrs = self.wrapped[name]
        formal = ', '.join(f'{t} a{i}' for i, t in enumerate(ps)) or 'void'
        wargs = [f'a{i}' if ptrs[i] else f'&a{i}' for i in range(len(ps))]
        wdecl = ', '.join(['void *'] * (len(ps) + (0 if void else 1))) or 'void'
        if void:
            return f'extern void w_{name}({wdecl});\nstatic void {name}({formal}) {{ w_{name}({", ".join(wargs)}); }}'
        return (f'extern void w_{name}({wdecl});\nstatic {ret} {name}({formal}) {{ {ret} r; '
                f'w_{name}({", ".join(wargs + ["&r"])}); return r; }}')

    def run(self):
        src = PRELUDE + '\n'.join(self.c_decl(d) for d in dict.fromkeys(self.decls)) + '\nint main(void) {\n' + '\n'.join(self.tests) + \
            '\n printf("%llu air runtime comparisons passed\\n", checks);\n return 0;\n}\n'
        c = self.work / 'test.c'
        c.write_text(src)
        exe = self.work / 'test'
        r = subprocess.run(['xcrun', 'clang', '-O1', '-w', str(c), *self.objects, '-o', str(exe), '-lm'],
                           capture_output=True, text=True)
        if r.returncode:
            raise AssertionError(r.stderr[-3000:])
        subprocess.run(['codesign', '-s', '-', str(exe)], check=True, capture_output=True)
        return subprocess.run([str(exe)], capture_output=True, text=True)


def ctype(t, signed=False):
    base = STY[t.scalar] if signed and t.scalar in STY else CTY[t.scalar]
    return base


def vec_decl(name, t):
    """typedef for T's C vector (ext_vector_type) and the C type name."""
    c = CTY[t.scalar]
    if t.n == 1:
        return '', c
    alias = f'{name}_t'
    return f'typedef {c} {alias} __attribute__((ext_vector_type({t.n})));', alias


def lane_loop(body, setup=''):
    """Simulated SIMD-groups: widths 8-32, masks from full to sparse; SETUP fills table, BODY runs per active lane."""
    return f'''for (width = 8; width <= 32; width *= 2) for (unsigned it = 0; it < 96; it++) {{
  active = it < 3 ? (uint32_t)((1ull << width) - 1) : rnd() & (uint32_t)((1ull << width) - 1);
  if (!active) continue;
  {setup}
  for (lane = 0; lane < width; lane++) if (on(lane)) {{ call_k = 0; {body} }}
}}'''


@unittest.skipUnless(shutil.which('xcrun'), 'needs Xcode (clang)')
class AirRuntime(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.tmp = Path(tempfile.mkdtemp(prefix='air-runtime-'))
        cls.src = air_runtime.sources(set(collective_runtime.sources()))

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.tmp, ignore_errors=True)

    def builder(self, tag):
        w = self.tmp / tag
        w.mkdir()
        return Builder(w)

    def check(self, b):
        r = b.run()
        self.assertEqual(r.returncode, 0, r.stderr[-2000:])
        self.assertIn('comparisons passed', r.stdout)
        return int(r.stdout.split()[0])

    def test_matrix_is_complete_and_never_duplicates(self):
        names = set(self.src)
        for t in air_runtime.types():
            for scope in ('simd', 'quad'):
                for op in ('sum', 'product', 'min', 'max') + (() if t.float else ('and', 'or', 'xor')):
                    n = f'air_{scope}_{op}_{t.suffix}'
                    self.assertTrue(n in names or n in collective_runtime.sources(), n)
        self.assertFalse(names & set(collective_runtime.sources()))
        self.assertFalse([n for n in names if re.match(r'air_simd_(shuffle|shuffle_up|shuffle_down|shuffle_xor|broadcast)_'
                                                         r'(?:[us]_)?v?\d*[fi]\d+$', n)])
        quad_ll = {re.search(r'@(air_quad_\w+)\(', p.read_text()).group(1)
                   for p in (Path(air_runtime.__file__).parents[1] / 'quad-shuffle').glob('*.ll')}
        self.assertTrue(quad_ll <= set(air_runtime.sources()))
        self.assertFalse(quad_ll & set(air_runtime.sources(quad_ll)))

    def scan_tests(self, b, pick):
        for t in pick:
            for scope in ('simd', 'quad'):
                ops = ('sum', 'product', 'min', 'max') + (() if t.float else ('and', 'or', 'xor'))
                for op in ops:
                    for prefix in (None, 'inclusive', 'exclusive'):
                        if prefix and op not in ('sum', 'product'):
                            continue
                        name = f'air_{scope}_' + (f'prefix_{prefix}_' if prefix else '') + f'{op}_{t.suffix}'
                        if name not in self.src:
                            continue
                        b.add(name, self.src[name])
                        td, cty = vec_decl(name, t)
                        b.decls += [td, f'extern {cty} {name}({cty});']
                        sc = CTY[t.scalar]
                        signed = t.signed
                        cmpty = STY[t.scalar] if signed else sc
                        ident = {'sum': '0', 'product': '1', 'and': '-1', 'or': '0', 'xor': '0'}.get(op)
                        if op in ('min', 'max'):
                            fold = (f'(acc_ = {"fminf" if op == "min" else "fmaxf"}((float)acc_, (float)x_))' if t.float else
                                    f'(acc_ = (({cmpty})x_ {"<" if op == "min" else ">"} ({cmpty})acc_) ? x_ : acc_)')
                        else:
                            sym = {'sum': '+', 'product': '*', 'and': '&', 'or': '|', 'xor': '^'}[op]
                            fold = f'(acc_ = ({sc})(acc_ {sym} x_))'
                        member = 'on(s)'
                        if scope == 'quad':
                            member += ' && s / 4 == lane / 4'
                        if prefix == 'inclusive':
                            member += ' && s <= lane'
                        if prefix == 'exclusive':
                            member += ' && s < lane'
                        n = t.n
                        setup = f'''{sc} vals_[32][4];
  for (unsigned s = 0; s < 32; s++) for (unsigned c = 0; c < {n}; c++) {{
    vals_[s][c] = ({sc})({"(float)((int)(rnd() % 9) - 4) * 0.5f" if t.float else "rnd() % 7 + 1"});
    table[s][c] = {bits_expr(t, "vals_[s][c]")}; }}
  slots = {n};'''
                        if op == 'sum' and t.float:
                            ident = '-0.0f'      # IEEE addition's identity, as the helpers start from
                        body = f'''{cty} in_;
  {"".join(f"in_{'[%d]' % c if n > 1 else ''} = vals_[lane][{c}]; " for c in range(n))}
  {cty} out_ = {name}(in_);
  for (unsigned c = 0; c < {n}; c++) {{
    {sc} acc_ = ({sc})({ident if op not in ("min", "max") else "0"}); int any_ = 0;
    for (unsigned s = 0; s < 32; s++) if ({member}) {{ {sc} x_ = vals_[s][c];
      if (!any_ && {"1" if op in ("min", "max") else "0"}) acc_ = x_; else {fold}; any_ = 1; }}
    {sc} got_ = {"out_[c]" if n > 1 else "out_"};
    if (any_ || {"0" if op in ("min", "max") else "1"}) if (memcmp(&got_, &acc_, sizeof acc_)) {{
      fprintf(stderr, "{name} width %u lane %u mask %x c %u: got %g want %g\\n", width, lane, active, c, (double)got_, (double)acc_); abort(); }}
    checks++; }}'''
                        b.tests.append(lane_loop(body, setup))

    def test_reductions_and_scans(self):
        b = self.builder('scan')
        pick = [air_runtime.T(base, n) for base, n in (('f32', 1), ('f16', 3), ('s_i8', 1), ('u_i16', 2), ('s_i32', 4),
                                                        ('u_i32', 1), ('s_i16', 1), ('u_i8', 4))]
        self.scan_tests(b, pick)
        self.assertGreater(self.check(b), 100000)

    def shuffle_family(self, b, name, t, srcfn, args='', fill=False):
        """A shuffle helper whose result in LANE is operand A at the lane SRCFN(lane) names (C expression giving
        (operand, source lane)), checked for every active source."""
        b.add(name, self.src[name])
        td, cty = vec_decl(name, t)
        sc = CTY[t.scalar]
        extra = ', '.join(f'uint16_t' for _ in args.split(',') if args) if args else ''
        params = f'{cty}' + (f', {cty}' if fill else '') + (', ' + extra if extra else '')
        b.decls += [td, f'extern {cty} {name}({params});']
        n = t.n
        setup = f'''{sc} vals_[2][32][4];
  for (unsigned o = 0; o < 2; o++) for (unsigned s = 0; s < 32; s++) for (unsigned c = 0; c < {n}; c++) {{
    vals_[o][s][c] = ({sc})({"(float)(rnd() % 1000) * 0.25f" if t.float else "rnd()"});
    table[s][o * {n} + c] = {bits_expr(t, "vals_[o][s][c]")}; }}
  slots = {2 * n if fill else n};'''
        call_args = ', '.join(['a_'] + (['f_'] if fill else []) + ([a.strip() for a in args.split(',')] if args else []))
        body = f'''{cty} a_, f_;
  {"".join(f"a_{'[%d]' % c if n > 1 else ''} = vals_[0][lane][{c}]; f_{'[%d]' % c if n > 1 else ''} = vals_[1][lane][{c}]; " for c in range(n))}
  {cty} out_ = {name}({call_args});
  unsigned op_ = 0, src_ = lane; {srcfn}
  if (on(src_)) for (unsigned c = 0; c < {n}; c++) {{
    {sc} got_ = {"out_[c]" if n > 1 else "out_"}, want_ = vals_[op_][src_][c];
    if (memcmp(&got_, &want_, sizeof got_)) {{ fprintf(stderr, "{name} width %u lane %u src %u: got %g want %g\\n", width, lane, src_, (double)got_, (double)want_); abort(); }}
    checks++; }}'''
        return setup, body

    def test_shuffles_fills_and_broadcasts(self):
        b = self.builder('shuffle')
        for t in (air_runtime.T('f32'), air_runtime.T('f16', 2), air_runtime.T('s_i8', 3), air_runtime.T('u_i32', 4)):
            s = t.suffix
            cases = []
            for d in (0, 1, 2, 3):
                cases += [
                    (f'air_quad_shuffle_{s}', f'src_ = (lane & ~3u) | ({d} & 3);', f'{d}'),
                    (f'air_quad_shuffle_xor_{s}', f'src_ = (lane & ~3u) | ((lane ^ {d}) & 3);', f'{d}'),
                    (f'air_quad_shuffle_up_{s}', f'src_ = (lane & 3) >= {d} ? lane - {d} : lane;', f'{d}'),
                    (f'air_quad_shuffle_down_{s}', f'src_ = (lane & 3) + {d} < 4 ? lane + {d} : lane;', f'{d}'),
                    (f'air_quad_shuffle_rotate_up_{s}', f'src_ = (lane & ~3u) | ((lane - {d}) & 3);', f'{d}'),
                    (f'air_quad_shuffle_rotate_down_{s}', f'src_ = (lane & ~3u) | ((lane + {d}) & 3);', f'{d}'),
                    (f'air_simd_shuffle_rotate_up_{s}', f'src_ = (lane + width - ({d} % width)) % width;', f'{d}'),
                    (f'air_simd_shuffle_rotate_down_{s}', f'src_ = (lane + {d}) % width;', f'{d}')]
            cases += [(f'air_simd_broadcast_first_{s}', 'src_ = __builtin_ctz(active);', ''),
                      (f'air_quad_broadcast_first_{s}', 'src_ = (lane & ~3u) | __builtin_ctz((active >> (lane & ~3u)) & 15);', '')]
            for name, fn, args in cases:
                if name in self.src:
                    setup, body = self.shuffle_family(b, name, t, fn, args)
                    b.tests.append(lane_loop(body, setup))
            for scope, mods in (('simd', (2, 4, 8)), ('quad', (2, 4))):
                for m in mods:
                    for d in range(m):
                        up = (f'unsigned j_ = lane % {m}, base_ = lane - j_; if (j_ >= {d}) src_ = lane - {d}; '
                              f'else {{ op_ = 1; src_ = base_ + j_ + {m} - {d}; }}')
                        down = (f'unsigned j_ = lane % {m}, base_ = lane - j_; if (j_ + {d} < {m}) src_ = lane + {d}; '
                                f'else {{ op_ = 1; src_ = base_ + j_ + {d} - {m}; }}')
                        for name, fn in ((f'air_{scope}_shuffle_and_fill_up_{s}', up), (f'air_{scope}_shuffle_and_fill_down_{s}', down)):
                            setup, body = self.shuffle_family(b, name, t, fn, f'{d}, {m}', fill=True)
                            b.tests.append(lane_loop(body, setup))
        self.assertGreater(self.check(b), 100000)

    def test_masks(self):
        b = self.builder('masks')
        for n in ('air_quad_is_first', 'air_quad_ballot', 'air_quad_active_threads_mask', 'air_simd_active_threads_mask_i64',
                  'air_get_simdgroup_size_i16'):
            b.add(n, self.src[n])
        b.decls += ['extern bool air_quad_is_first(void);', 'extern uint16_t air_quad_ballot(bool);',
                    'extern uint16_t air_quad_active_threads_mask(void);', 'extern uint64_t air_simd_active_threads_mask_i64(void);',
                    'extern uint16_t air_get_simdgroup_size_i16(void);']
        setup = 'bool p_[32]; for (unsigned s = 0; s < 32; s++) { p_[s] = rnd() & 1; table[s][0] = p_[s]; } slots = 1;'
        body = '''unsigned q_ = lane & ~3u, qm_ = (active >> q_) & 15;
  assert(air_quad_is_first() == ((qm_ & ((1u << (lane & 3)) - 1)) == 0));
  call_k = 0; uint16_t v_ = air_quad_ballot(p_[lane]), want_ = 0;
  for (unsigned k = 0; k < 4; k++) if (on(q_ + k) && p_[q_ + k]) want_ |= 1 << k;
  if (v_ != want_) { fprintf(stderr, "quad_ballot width %u lane %u mask %x: %x want %x\\n", width, lane, active, v_, want_); abort(); }
  assert(air_quad_active_threads_mask() == qm_);
  assert(air_simd_active_threads_mask_i64() == active);
  assert(air_get_simdgroup_size_i16() == width);
  checks += 5;'''
        b.tests.append(lane_loop(body, setup))
        self.assertGreater(self.check(b), 10000)

    def test_math(self):
        b = self.builder('math')
        for n in ('air_frexp_f32', 'air_frexp_v2f32', 'air_frexp_f16', 'air_ilogb_f32', 'air_ilogb_v3f32', 'air_ilogb_f16',
                  'air_interleave_i16', 'air_interleave_i32', 'air_interleave_i64', 'air_deinterleave_i16',
                  'air_deinterleave_i32', 'air_deinterleave_i64'):
            b.add(n, self.src[n])
        b.decls += ['typedef float f2 __attribute__((ext_vector_type(2)));', 'typedef float f3 __attribute__((ext_vector_type(3)));',
                    'typedef int32_t i2 __attribute__((ext_vector_type(2)));', 'typedef int32_t i3 __attribute__((ext_vector_type(3)));',
                    'typedef uint8_t c2 __attribute__((ext_vector_type(2)));', 'typedef uint16_t s2 __attribute__((ext_vector_type(2)));',
                    'typedef uint32_t u2 __attribute__((ext_vector_type(2)));',
                    'extern float air_frexp_f32(float, int32_t *);', 'extern f2 air_frexp_v2f32(f2, i2 *);',
                    'extern _Float16 air_frexp_f16(_Float16, int32_t *);', 'extern int32_t air_ilogb_f32(float);',
                    'extern i3 air_ilogb_v3f32(f3);', 'extern int32_t air_ilogb_f16(_Float16);',
                    'extern uint16_t air_interleave_i16(c2);', 'extern uint32_t air_interleave_i32(s2);',
                    'extern uint64_t air_interleave_i64(u2);', 'extern c2 air_deinterleave_i16(uint16_t);',
                    'extern s2 air_deinterleave_i32(uint32_t);', 'extern u2 air_deinterleave_i64(uint64_t);',
                    'static int ilogb_ref(float x) { if (x == 0 || isnan(x)) return INT32_MIN; if (isinf(x)) return INT32_MAX; return ilogbf(x); }',
                    'static uint64_t spread(uint64_t v, unsigned bits) { uint64_t r = 0; for (unsigned i = 0; i < bits; i++) r |= ((v >> i) & 1) << (2 * i); return r; }']
        b.tests.append(r'''{
  float special[] = {0.0f, -0.0f, 1.0f, -1.5f, 0.75f, 3.0e38f, 1.0e-40f, -2.0e-45f, 1.17549435e-38f, INFINITY, -INFINITY, NAN, 123.456f, 0.5f};
  for (unsigned k = 0; k < 200000; k++) {
    float x; if (k < sizeof special / sizeof *special) x = special[k]; else { uint32_t u = rnd(); memcpy(&x, &u, 4); }
    int e = 7, ew = 0; float m = air_frexp_f32(x, &e), mw = frexpf(x, &ew);
    if (isinf(x) || isnan(x)) { ew = 0; mw = x; }
    if (!(memcmp(&m, &mw, 4) == 0 || (isnan(m) && isnan(mw))) || e != ew) { fprintf(stderr, "frexp %a: %a %d want %a %d\n", x, m, e, mw, ew); abort(); }
    if (air_ilogb_f32(x) != ilogb_ref(x)) { fprintf(stderr, "ilogb %a: %d want %d\n", x, air_ilogb_f32(x), ilogb_ref(x)); abort(); }
    _Float16 h = (_Float16)x; int eh = 0, ehw = 0; _Float16 mh = air_frexp_f16(h, &eh); float mhw = frexpf((float)h, &ehw);
    if (isinf((float)h) || isnan((float)h)) { ehw = 0; mhw = (float)h; }
    if (!((float)mh == mhw || (isnan((float)mh) && isnan(mhw))) || eh != ehw) { fprintf(stderr, "frexp half %a: %a %d want %a %d\n", (double)h, (double)mh, eh, mhw, ehw); abort(); }
    if (air_ilogb_f16(h) != ilogb_ref((float)h)) { fprintf(stderr, "ilogb half %a\n", (double)h); abort(); }
    f2 v = {x, -x * 3.0f}; i2 ev; f2 mv = air_frexp_v2f32(v, &ev); int e1;
    float r1 = frexpf(v.y, &e1); if (isinf(v.y) || isnan(v.y)) { e1 = 0; r1 = v.y; }
    if (!((mv.y == r1 || (isnan(mv.y) && isnan(r1))) && ev.y == e1)) { fprintf(stderr, "frexp v2 %a\n", v.y); abort(); }
    f3 w = {x, 2.0f, -x}; i3 lw = air_ilogb_v3f32(w); if (lw.x != ilogb_ref(x) || lw.y != 1 || lw.z != ilogb_ref(-x)) abort();
    uint32_t a = rnd(), c = rnd();
    c2 bb = {(uint8_t)a, (uint8_t)c}; if (air_interleave_i16(bb) != (uint16_t)(spread((uint8_t)a, 8) | spread((uint8_t)c, 8) << 1)) abort();
    s2 ss = {(uint16_t)a, (uint16_t)c}; if (air_interleave_i32(ss) != (uint32_t)(spread((uint16_t)a, 16) | spread((uint16_t)c, 16) << 1)) abort();
    u2 uu = {a, c}; uint64_t il = air_interleave_i64(uu); if (il != (spread(a, 32) | spread(c, 32) << 1)) abort();
    u2 back = air_deinterleave_i64(il); if (back.x != a || back.y != c) abort();
    s2 b32 = air_deinterleave_i32(air_interleave_i32(ss)); if (b32.x != ss.x || b32.y != ss.y) abort();
    c2 b16 = air_deinterleave_i16(air_interleave_i16(bb)); if (b16.x != bb.x || b16.y != bb.y) abort();
    checks += 9;
  }
}''')
        self.assertGreater(self.check(b), 1000000)

    def test_positions_bits_and_packed_floats(self):
        b = self.builder('extras')
        names = ['air_get_local_size_i16', 'air_get_group_id_i16', 'air_extract_bits_u_i64', 'air_extract_bits_s_i64',
                 'air_insert_bits_u_i64', 'air_insert_bits_s_i64', 'air_unpack_unorm_rg11b10f_v3f32',
                 'air_unpack_unorm_rgb9e5_v3f32', 'air_unpack_unorm_rg11b10f_v3f16', 'air_unpack_unorm_rgb9e5_v3f16']
        for f in ('thread_index_in_simdgroup', 'simdgroup_index_in_threadgroup', 'simdgroups_per_threadgroup',
                  'local_linear_id'):
            names += [f'air_get_{f}_i16', f'air_get_{f}_i32']
        names.append('air_get_simdgroup_size_i32')
        for n in names:
            b.add(n, self.src[n])
        b.decls += ['typedef float f3 __attribute__((ext_vector_type(3)));',
                    'typedef _Float16 h3 __attribute__((ext_vector_type(3)));',
                    'extern uint16_t air_get_local_size_i16(uint16_t);', 'extern uint16_t air_get_group_id_i16(uint16_t);',
                    'extern uint64_t air_extract_bits_u_i64(uint64_t, uint32_t, uint32_t);',
                    'extern uint64_t air_extract_bits_s_i64(uint64_t, uint32_t, uint32_t);',
                    'extern uint64_t air_insert_bits_u_i64(uint64_t, uint64_t, uint32_t, uint32_t);',
                    'extern uint64_t air_insert_bits_s_i64(uint64_t, uint64_t, uint32_t, uint32_t);',
                    'extern f3 air_unpack_unorm_rg11b10f_v3f32(uint32_t);', 'extern f3 air_unpack_unorm_rgb9e5_v3f32(uint32_t);',
                    'extern h3 air_unpack_unorm_rg11b10f_v3f16(uint32_t);', 'extern h3 air_unpack_unorm_rgb9e5_v3f16(uint32_t);',
                    *[f'extern uint{w}_t air_get_{f}_i{w}(void);' for f in ('thread_index_in_simdgroup', 'simdgroup_index_in_threadgroup',
                      'simdgroups_per_threadgroup', 'local_linear_id') for w in (16, 32)],
                    'extern uint32_t air_get_simdgroup_size_i32(void);',
                    # references from the definitions (D3D's R11G11B10_FLOAT and R9G9B9E5_SHAREDEXP)
                    'static float uf(uint32_t v, unsigned mb) { unsigned e = (v >> mb) & 31, m = v & ((1u << mb) - 1);'
                    ' if (e == 0) return ldexpf((float)m, -14 - (int)mb); if (e == 31) return m ? NAN : INFINITY;'
                    ' return ldexpf(1.0f + (float)m / (float)(1u << mb), (int)e - 15); }',
                    'static uint64_t ref_ext(uint64_t v, unsigned o, unsigned n, int s) { if (n == 0) return 0; if (n == 64) return v;'
                    ' uint64_t f = (v >> o) & ((1ull << n) - 1); if (s && (f >> (n - 1)) & 1) f |= ~0ull << n; return f; }',
                    'static uint64_t ref_ins(uint64_t b, uint64_t x, unsigned o, unsigned n) { if (n == 64) return x;'
                    ' uint64_t m = ((1ull << n) - 1) << o; return (b & ~m) | ((x << o) & m); }',
                    'static int same(float a, float b) { return a == b || (isnan(a) && isnan(b)); }']
        b.tests.append(r'''{
  for (unsigned k = 0; k < 400000; k++) {
    uint64_t v = ((uint64_t)rnd() << 32) | rnd(), x = ((uint64_t)rnd() << 32) | rnd();
    unsigned n = rnd() % 65, o = n == 64 ? 0 : rnd() % (65 - n);
    if (air_extract_bits_u_i64(v, o, n) != ref_ext(v, o, n, 0) || air_extract_bits_s_i64(v, o, n) != ref_ext(v, o, n, 1) ||
        air_insert_bits_u_i64(v, x, o, n) != ref_ins(v, x, o, n) || air_insert_bits_s_i64(v, x, o, n) != ref_ins(v, x, o, n)) {
      fprintf(stderr, "bits %llx %llx %u %u\n", (unsigned long long)v, (unsigned long long)x, o, n); abort(); }
    checks += 4;
  }
  for (uint64_t w = 0; w < (1ull << 32); w += 4093) {   /* every exponent and mantissa pattern of each field */
    uint32_t v = (uint32_t)w * 2654435761u;
    f3 a = air_unpack_unorm_rg11b10f_v3f32(v); h3 ah = air_unpack_unorm_rg11b10f_v3f16(v);
    float ra[3] = {uf(v & 0x7ff, 6), uf((v >> 11) & 0x7ff, 6), uf(v >> 22, 5)};
    unsigned e = v >> 27; float sc = ldexpf(1.0f, (int)e - 24);
    float rb[3] = {(float)(v & 511) * sc, (float)((v >> 9) & 511) * sc, (float)((v >> 18) & 511) * sc};
    f3 bb = air_unpack_unorm_rgb9e5_v3f32(v); h3 bh = air_unpack_unorm_rgb9e5_v3f16(v);
    for (int c = 0; c < 3; c++)
      if (!same(a[c], ra[c]) || !same((float)ah[c], ra[c]) || !same(bb[c], rb[c]) || !same((float)bh[c], rb[c])) {
        fprintf(stderr, "packed %08x [%d]: %a %a want %a; %a %a want %a\n", v, c, a[c], (double)ah[c], ra[c], bb[c], (double)bh[c], rb[c]); abort(); }
    checks += 12;
  }
  unsigned shapes[][3] = {{64, 1, 1}, {8, 8, 1}, {5, 3, 2}, {32, 4, 2}, {7, 1, 9}};
  for (unsigned s = 0; s < 5; s++)
    for (width = 8; width <= 32; width *= 2) {
      memcpy(lsize, shapes[s], sizeof lsize);
      unsigned total = lsize[0] * lsize[1] * lsize[2];
      for (unsigned t = 0; t < total; t++) {
        lid[0] = t % lsize[0]; lid[1] = (t / lsize[0]) % lsize[1]; lid[2] = t / (lsize[0] * lsize[1]);
        lane = t % width; gid[0] = 3; gid[1] = 5; gid[2] = 7;
        if (air_get_local_linear_id_i32() != t || air_get_local_linear_id_i16() != t ||
            air_get_simdgroup_index_in_threadgroup_i32() != t / width || air_get_simdgroup_index_in_threadgroup_i16() != t / width ||
            air_get_simdgroups_per_threadgroup_i32() != (total + width - 1) / width ||
            air_get_simdgroups_per_threadgroup_i16() != (total + width - 1) / width ||
            air_get_thread_index_in_simdgroup_i32() != lane || air_get_thread_index_in_simdgroup_i16() != lane ||
            air_get_simdgroup_size_i32() != width) { fprintf(stderr, "positions %u %u\n", s, t); abort(); }
        for (uint16_t d = 0; d < 4; d++)
          if (air_get_local_size_i16(d) != (d < 3 ? lsize[d] : 1) || air_get_group_id_i16(d) != (d < 3 ? gid[d] : 0)) abort();
        checks += 17;
      }
    }
}''')
        self.assertGreater(self.check(b), 4000000)

    def test_float_atomics_and_lod_build(self):
        # one thread: the compare-and-swap loop's result and the stored value; the LOD bodies build for every shape
        b = self.builder('atomics')
        for n in ('air_atomic_global_add_f32', 'air_atomic_global_sub_f32', 'air_atomic_local_add_f32',
                  'air_atomic_global_load_f32', 'air_atomic_global_store_f32'):
            t = self.src[n].replace('llvm.igil.atom.cmpxchgi32.global', 'test_cas').replace('llvm.igil.atom.cmpxchgi32.local', 'test_cas')
            t = re.sub(r'addrspace\(\d\)', '', t)
            b.add(n, t)
        b.decls += ['uint32_t test_cas(uint32_t z, uint32_t *p, uint32_t cmp, uint32_t v) { uint32_t o = *p; if (o == cmp) *p = v; return o; }',
                    'extern float air_atomic_global_add_f32(float *, float, int, int, bool);',
                    'extern float air_atomic_global_sub_f32(float *, float, int, int, bool);',
                    'extern float air_atomic_local_add_f32(float *, float, int, int, bool);',
                    'extern float air_atomic_global_load_f32(float *, int, int, bool);',
                    'extern void air_atomic_global_store_f32(float *, float, int, int, bool);']
        b.tests.append(r'''{
  float m = 1.25f;
  if (air_atomic_global_add_f32(&m, 2.5f, 0, 2, 0) != 1.25f || m != 3.75f) abort();
  if (air_atomic_global_sub_f32(&m, 0.75f, 0, 2, 0) != 3.75f || m != 3.0f) abort();
  if (air_atomic_local_add_f32(&m, -3.0f, 0, 1, 0) != 3.0f || m != 0.0f) abort();
  air_atomic_global_store_f32(&m, -7.5f, 0, 2, 0); if (air_atomic_global_load_f32(&m, 0, 2, 0) != -7.5f) abort();
  checks += 4;
}''')
        self.assertEqual(self.check(b), 4)
        lods = [n for n in self.src if n.startswith('air_calculate_')]
        self.assertEqual(len(lods), 18)
        for n in lods:
            self.assertIn('@llvm.igil.resinfo.(', self.src[n])
            self.assertNotIn('query_lod', self.src[n])


    # Apple's lane layout, as an Apple GPU reports it (thread_elements() of a loaded 0..63 matrix, lane by lane):
    # lane l holds elements LAYOUT[l] and LAYOUT[l] + 1 (row-major). Written out, not computed, so that the blocks'
    # own arithmetic is checked against the measurement.
    LAYOUT = (0, 2, 8, 10, 16, 18, 24, 26, 4, 6, 12, 14, 20, 22, 28, 30,
              32, 34, 40, 42, 48, 50, 56, 58, 36, 38, 44, 46, 52, 54, 60, 62)

    def matrix_prelude(self, b):
        b.decls += ['typedef float mf __attribute__((ext_vector_type(64)));',
                    'typedef _Float16 mh __attribute__((ext_vector_type(64)));',
                    'typedef uint64_t l2 __attribute__((ext_vector_type(2)));',
                    'static const unsigned layout_[32] = {%s};' % ', '.join(map(str, self.LAYOUT)),
                    # floats with low mantissa bits set; halves of every bit pattern in [2^-6, 4), either sign
                    'static float rf_(void) { return (float)((int)(rnd() % 4096) - 2048) / 512.0f + (float)(rnd() % 1024) / 1048576.0f; }',
                    'static float rh_(void) { _Float16 h; uint16_t u; do { u = (uint16_t)rnd() & 0x7fff; memcpy(&h, &u, 2); }'
                    ' while (!(h < (_Float16)4.0f) || (u >> 10) < 9); float f = h; return rnd() & 1 ? -f : f; }']

    def test_simdgroup_matrix_layout_load_store_init(self):
        """load, store, init_diag and init_filled put each lane's two elements where Apple's layout has them, and
        thread_elements() (vector elements 0 and 1) reads and writes those same elements."""
        b = self.builder('matrix-ls')
        self.matrix_prelude(b)
        for sc, m, c in (('f32', 'mf', 'float'), ('f16', 'mh', '_Float16')):
            names = {k: f'air_simdgroup_matrix_8x8_{k}_v64{sc}_{x}' for k, x in
                     (('init_diag', sc), ('init_filled', sc), ('load', f'p1{sc}'), ('store', f'p3{sc}'))}
            for n in names.values():
                b.add(n, re.sub(r' addrspace\(\d\)', '', self.src[n]))
            b.decls += [f'extern {m} {names["init_diag"]}({c});', f'extern {m} {names["init_filled"]}({c});',
                        f'extern {m} {names["load"]}({c} *, l2, l2, l2);',
                        f'extern void {names["store"]}({m}, {c} *, l2, l2, l2);']
            gen = 'rf_()' if sc == 'f32' else 'rh_()'
            b.tests.append(LS_TEST % dict(c=c, m=m, sc=sc, gen=gen, load=names['load'], store=names['store'],
                                          diag=names['init_diag'], fill=names['init_filled']))
        self.assertEqual(self.check(b), 2 * 300 * (32 * 2 * 3 + 256))

    def test_simdgroup_matrix_multiply_accumulate(self):
        """Every multiply_accumulate.D.A.B.C against a reference product: each lane passes its share (thread_elements,
        in the measured layout) and gets the two elements of D the layout gives it. The reference rounds as an Apple
        GPU does (measured, all 16 type combinations bit for bit): a fused multiply-add per k = 0..7 in float from C,
        rounded once to D; all half: a half fma per step."""
        b = self.builder('matrix-mma')
        self.matrix_prelude(b)
        ty = {'f32': ('mf', 'float', 'rf_()'), 'f16': ('mh', '_Float16', 'rh_()')}
        combos = 0
        for d in ty:
            for a in ty:
                for bt in ty:
                    for c in ty:
                        n = f'air_simdgroup_matrix_8x8_multiply_accumulate_v64{d}_v64{a}_v64{bt}_v64{c}'
                        b.add(n, self.src[n])
                        b.decls.append(f'extern {ty[d][0]} {n}({ty[a][0]}, {ty[bt][0]}, {ty[c][0]});')
                        half = d == a == bt == c == 'f16'
                        # all half: the product of two halves is exact in double, and so is its sum with a half
                        # whenever the sum can round to a half tie: one rounding, a half fma
                        step = ('acc = (float)(_Float16)fma((double)A[r * 8 + k], (double)B[k * 8 + cc], (double)acc);'
                                if half else 'acc = fmaf((float)A[r * 8 + k], (float)B[k * 8 + cc], acc);')
                        b.tests.append(MMA_TEST % dict(
                            n=n, step=step, ma=ty[a][0], mb=ty[bt][0], mc=ty[c][0], md=ty[d][0], ca=ty[a][1],
                            cb=ty[bt][1], cc=ty[c][1], cd=ty[d][1], ga=ty[a][2], gb=ty[bt][2], gc=ty[c][2]))
                        combos += 1
        self.assertEqual(combos, 16)
        self.assertEqual(self.check(b), 16 * 120 * 64)

    def test_simdgroup_matrix_mixed_use(self):
        """A kernel's mix, as MLX writes it: A loaded, B written through thread_elements(), C from init_diag; D read
        through thread_elements() and stored; both checked against the product of the whole matrices."""
        b = self.builder('matrix-mix')
        self.matrix_prelude(b)
        names = ['air_simdgroup_matrix_8x8_load_v64f32_p1f32', 'air_simdgroup_matrix_8x8_init_diag_v64f32_f32',
                 'air_simdgroup_matrix_8x8_multiply_accumulate_v64f32_v64f32_v64f32_v64f32',
                 'air_simdgroup_matrix_8x8_store_v64f32_p3f32']
        for n in names:
            b.add(n, re.sub(r' addrspace\(\d\)', '', self.src[n]))
        b.decls += [f'extern mf {names[0]}(float *, l2, l2, l2);', f'extern mf {names[1]}(float);',
                    f'extern mf {names[2]}(mf, mf, mf);', f'extern void {names[3]}(mf, float *, l2, l2, l2);']
        b.tests.append(MIX_TEST % dict(load=names[0], diag=names[1], mma=names[2], store=names[3]))
        self.assertEqual(self.check(b), 200 * 64)

    def test_simdgroup_matrix_family(self):
        """Init, load and store for float and half (device and threadgroup memory) and multiply_accumulate for every
        combination of float and half: 28 blocks, each taking its lane from the Intel intrinsic."""
        m = sorted(n for n in self.src if n.startswith('air_simdgroup_matrix_8x8_'))
        self.assertEqual(len(m), 28)
        for n in m:
            if 'filled' not in n:
                self.assertIn('@llvm.igil.get.simd.id()', self.src[n], n)
            if 'multiply' in n:
                self.assertEqual(self.src[n].count('@llvm.igil.simd.shuffle(i32'), 24 + 1, n)  # 24 calls, the declaration


if __name__ == '__main__':
    unittest.main()
