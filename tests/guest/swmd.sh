#!/bin/sh
# Persist supported Optional records; install before the first guest request.
# Two fresh captures must be byte-identical. No captured calls are replayed.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
OUT=${OUT:-$(mktemp -d -t hao-swmd)}
HAO=${HAO:-${B:-$repo/build-ts}/hao}
mkdir -p "$OUT"
OUT=$(cd "$OUT" && pwd)
xcrun clang -arch x86_64 -I"$repo/include" "$here/swmd-shape.c" "$repo/src/swmd.c" -o "$OUT/swmd-shape"
codesign -f -s - "$OUT/swmd-shape" 2>/dev/null
timeout -s KILL 10 "$OUT/swmd-shape"
for arch in arm64 arm64e; do
    xcrun swiftc -Onone -target "$arch-apple-macos27.0" -module-name swmd -o "$OUT/swmd.$arch" "$here/swmd.swift"
    codesign -f -s - "$OUT/swmd.$arch" 2>/dev/null
done
timeout -s KILL 30 "$OUT/swmd.arm64" unused 0 1 > "$OUT/native.out"
run() { timeout -s KILL 40 "$HAO" "$OUT/swmd.arm64e" "$1" "$2" "$3" > "$OUT/run.out" 2> "$OUT/run.err"; cmp "$OUT/native.out" "$OUT/run.out"; }
for depth in 1 2; do
    run "$OUT/a$depth.swmd" 0 "$depth"
    run "$OUT/b$depth.swmd" 0 "$depth"
    cmp "$OUT/a$depth.swmd" "$OUT/b$depth.swmd"
    run "$OUT/a$depth.swmd" 1 "$depth"
    grep -q "swmd-fixture: adopted $depth" "$OUT/run.err"
done
run "$OUT/a2.swmd" 6 2
run "$OUT/a2.swmd" 3 2
grep -q 'swmd-fixture: adopted 0' "$OUT/run.err"
run "$OUT/a2.swmd" 5 2
grep -q 'swmd-fixture: adopted 1' "$OUT/run.err"
run "$OUT/a2.swmd" 4 2
[ "$(awk '/swmd-fixture: adopted/ {sum+=$NF} END {print sum}' "$OUT/run.err")" = 2 ]
# A persisted metadata record has the same canonical identity in every engine.
timeout -s KILL 60 "$HAO" --interp "$OUT/swmd.arm64e" "$OUT/a2.swmd" 1 2 > "$OUT/interp.out" 2> "$OUT/interp.err"
cmp "$OUT/native.out" "$OUT/interp.out"
grep -q 'swmd-fixture: adopted 2' "$OUT/interp.err"
mkdir -m 700 "$OUT/aot"
timeout -s KILL 120 "$HAO" --aot --cache "$OUT/aot" "$OUT/swmd.arm64e" > "$OUT/aot-build.out" 2> "$OUT/aot-build.err"
HAO_CACHE="$OUT/aot" HAO_VERBOSE=1 timeout -s KILL 60 "$HAO" "$OUT/swmd.arm64e" "$OUT/a2.swmd" 1 2 > "$OUT/aot.out" 2> "$OUT/aot.err"
cmp "$OUT/native.out" "$OUT/aot.out"
grep -q 'AOT cache .* loaded:' "$OUT/aot.err"
grep -q 'swmd-fixture: adopted 2' "$OUT/aot.err"
# Production startup reads the same trusted directory selected for AOT.
mkdir -m 700 "$OUT/startup"
uuid=$(dwarfdump --uuid "$OUT/swmd.arm64e" | awk '{print tolower($2)}' | tr -d '-')
cp "$OUT/a2.swmd" "$OUT/startup/$uuid.swmd"
HAO_CACHE="$OUT/startup" HAO_VERBOSE=1 HAO_METADATA_COUNT=1 timeout -s KILL 40 "$HAO" "$OUT/swmd.arm64e" "$OUT/a2.swmd" 1 2 > "$OUT/startup.out" 2> "$OUT/startup.err"
cmp "$OUT/native.out" "$OUT/startup.out"
grep -q 'swmd: .*: 2 Optional records adopted' "$OUT/startup.err"
grep -q 'swmd-fixture: adopted 0' "$OUT/startup.err"
# Adopted records are heap-backed, but are not runtime construction misses.
grep -Eq 'hao-metadata: report .* prebuilt [1-9][0-9]*' "$OUT/startup.err"
if grep -E 'hao-metadata-built .*type=Swift.Optional<.*swmd.Token' "$OUT/startup.err"; then
    echo 'adopted Optional metadata was misclassified as built' >&2
    exit 1
fi
# Alter one independent format/identity/reference property per fresh process.
python3 - "$OUT" <<'PY'
import pathlib,struct,sys
p=pathlib.Path(sys.argv[1]); data=(p/'a2.swmd').read_bytes()
# Header 128 bytes, record 168 bytes. Structural and relocation rejects.
assert len(data)==128+2*168
for name,offset,value,fmt in [('version',8,99,'I'),('identity',16,0,'Q'),('count',104,513,'I'),
                            ('kind',128,99,'I'),('dependency',300,2,'I'),('cycle',300,1,'I'),
                            ('function',128+56,0xffffffffffffffff,'Q'),
                            ('latefunction',128+168+56,0xffffffffffffffff,'Q'),('argument',128+8,0xfffffffffffffff8,'Q'),('descriptor',128+32,0xffffffffffffffff,'Q'),
                            ('witnessflags',128+56+80,0x1200007,'Q'),('generator',32,0,'Q'),('cache',48,0,'Q'),('swift',64,0,'Q'),('cdhash',80,0,'Q')]:
    b=bytearray(data);struct.pack_into('<'+fmt,b,offset,value)
    b[120:128]=bytes(8);h=14695981039346656037
    for byte in b: h=((h^byte)*1099511628211)&((1<<64)-1)
    struct.pack_into('<Q',b,120,h);(p/(name+'.swmd')).write_bytes(b)
(p/'truncated.swmd').write_bytes(data[:-1])
b=bytearray(data);b[-1]^=1;(p/'corrupt.swmd').write_bytes(b)
(p/'writable.swmd').write_bytes(data);(p/'writable.swmd').chmod(0o666)
(p/'symlink.swmd').symlink_to(p/'a2.swmd')
PY
for name in version identity count kind dependency cycle function latefunction argument descriptor witnessflags generator cache swift cdhash truncated corrupt writable symlink; do
    run "$OUT/$name.swmd" 2 2
    grep -q 'swmd-fixture: refused adopted 0' "$OUT/run.err"
done
printf 'swmd: PASS (two independent builds, fresh canonical adoption, nested dependency, native/JIT/interpreter/AOT values, existing/racing canonical entries, startup, 19 artifact refusals, unsupported ABI/VWT flags and unreadable metadata)\n'
