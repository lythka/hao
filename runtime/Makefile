# hao — arm64e -> x86_64 translator ("reverse Rosetta").
# Host artifacts are x86_64; oracle tools are native arm64.
# MACOS_MIN is the deployment target of every x86_64 artifact (hao, libhao,
# hao-stub, front/stub.o; tools/hao-embed relinks stubs with the minos it reads
# from front/stub.o). Build another target into its own directory, e.g.
#   make B=build/macos-26.0                    (macOS 26 Tahoe userspace)
# A build directory named macos-VER implies MACOS_MIN=VER (default 27.0), and
# a MACOS_MIN that contradicts that name is an error.
CC        := clang
B         := build
B_MIN     := $(patsubst macos-%,%,$(filter macos-%,$(notdir $(B:/=))))
MACOS_MIN := $(or $(B_MIN),27.0)
ifneq ($(B_MIN),)
ifneq ($(B_MIN),$(MACOS_MIN))
$(error B=$(B) is the macOS $(B_MIN) build directory, not MACOS_MIN=$(MACOS_MIN))
endif
endif
# The CPU profile hao-x86_64-avx-cx16-v1 (docs/releases.md): Intel Macs with AVX, so also SSSE3, SSE4.1,
# SSE4.2, POPCNT and CMPXCHG16B. Compiled code and the translator use at most x86-64-v2 (no VEX encodings:
# Rosetta, where the tests run, has no AVX), except vzeroupper where CPUID and XCR0 report AVX state
# (src/translate/jit.c hao_vzeroupper); src/loader/main.c refuses a CPU without the profile at startup.
ARCH      := -arch x86_64 -mmacosx-version-min=$(MACOS_MIN) -march=x86-64-v2
# Debug info names sources and objects relative to the checkout, and the debug
# map and libhaocore.a carry no file times (ZERO_AR_DATE), so the same commit
# gives the same bytes in any checkout, worktree or rebuild.
export ZERO_AR_DATE := 1
REPRO     := -ffile-prefix-map=$(CURDIR)=.
# TEST_SWITCHES=1: a build that reads the test-only switches (HAO_LIBVAL_USER,
# HAO_SIGRETURN_USER, ...; src/aot/aot_policy.c). Never the build that ships.
ifdef TEST_SWITCHES
REPRO     += -DHAO_TEST_SWITCHES
endif
# Legacy isolated image-trial build flag. Fixed-volume mapped-cache admission
# is also present in normal builds; fixture pins still require TEST_SWITCHES.
ifdef MAPPED_AOT_TRIAL
ifneq ($(strip $(TEST_SWITCHES)$(SURVEY)),)
$(error MAPPED_AOT_TRIAL requires its own build without TEST_SWITCHES or SURVEY)
endif
REPRO     += -DHAO_MAPPED_AOT_TRIAL
endif
# SURVEY=1: a diagnostics build for a survey image, which honours
# hao_swift_value_audit=1 (src/aot/opts.c BOOT_SURVEY). Never the build that ships.
ifdef SURVEY
REPRO     += -DHAO_SURVEY_BUILD
endif
# Measurement-only value-walk census; enable HAO_METADATA_COUNT to collect
# and post org.hao.metadata.snapshot to report. Never a release build.
ifdef VALUE_PROFILE
REPRO     += -DHAO_VALUE_PROFILE
endif
# PERF=1: time and crossing counters (include/hao/perf.h; HAO_PERF=1, then org.hao.perf.snapshot reports).
# Build it apart: make PERF=1 B=build-perf all. Never a release build.
ifdef PERF
REPRO     += -DHAO_PERF_BUILD
endif
SWMD_DIR  := ../cryptex/swift
SRC_INC   := -Isrc -Isrc/gen -Isrc/translate -Isrc/aot -Isrc/bridge/abi -Isrc/bridge/swift -Isrc/loader
SRC_INCS  := $(wildcard include/hao/*.h $(SWMD_DIR)/hao/*.h src/gen/*.inc src/translate/*.inc src/bridge/swift/*.inc)
WARN      := -Wall -Wextra -Wno-unused-parameter -Wno-missing-field-initializers
CFLAGS    := $(ARCH) -std=gnu11 -O2 -g -ffp-contract=off $(WARN) -Iinclude -I$(SWMD_DIR) $(SRC_INC) -mcx16 $(REPRO)
OSO       := -Wl,-oso_prefix,$(CURDIR)/
# Changing MACOS_MIN in one B rebuilds everything there.
MIN_STAMP := $(B)/.macos-min-$(MACOS_MIN)$(if $(MAPPED_AOT_TRIAL),-mapped-trial)$(if $(TEST_SWITCHES),-test-switches)$(if $(SURVEY),-survey)$(if $(VALUE_PROFILE),-value-profile)$(if $(PERF),-perf)

CORE := src/translate/a64_interp.c src/translate/a64_simd.c src/translate/a64_fp.c src/translate/sysreg.c src/translate/x86_emit.c \
        src/translate/a64_imm.c src/translate/a64_cond.c src/translate/a64_regs.c src/aot/aot_mapped.c src/aot/aot_policy.c src/aot/opts.c src/bridge/abi/ifunit.c src/loader/gmap.c src/translate/x86args.c src/translate/cpufeat.c \
        src/bridge/abi/native_callback.c src/bridge/swift/swmd.c src/bridge/swift/swmd_graph.c
CORE_O := $(patsubst src/%.c,$(B)/%.o,$(CORE)) $(B)/swmd_provider.o

RT := src/bridge/abi/ffi_bridge.c src/loader/spawn_pref.c src/loader/companions.c src/bridge/abi/bridge.c src/loader/macho.c src/loader/code.c src/loader/libval.c src/loader/dsc.c src/loader/commpage.c src/loader/runtime.c src/bridge/abi/interpose.c src/bridge/abi/varsniff.c src/bridge/abi/vafmt.c src/loader/syscall.c src/loader/signals.c src/bridge/abi/objc.c src/bridge/abi/regvar.c src/bridge/abi/abi.c src/bridge/abi/blocks.c src/bridge/abi/fnslots.c src/bridge/swift/swiftmeta.c src/bridge/swift/swiftobjects.c src/bridge/abi/callbacks.c src/bridge/abi/gss.c src/bridge/abi/cxxstr.c src/bridge/abi/thunks.c src/bridge/abi/libm.c src/bridge/abi/vecsig.c src/bridge/swift/swift.c src/bridge/swift/swiftcc.c src/translate/jit.c src/loader/trust.c src/loader/idlist.c src/loader/guest_sig.c src/loader/main.c src/loader/unwind.c
RT += src/bridge/swift/swiftresult.c src/bridge/swift/swiftvalue.c src/bridge/swift/swiftschema.c src/bridge/swift/swiftcall.c
RT += src/bridge/swift/async_contract.c src/bridge/abi/valist_builder.c
RT += src/bridge/swift/metacount.c src/bridge/swift/leaf.c src/bridge/swift/swmd_runtime.c src/bridge/swift/swmd_admit.c src/bridge/swift/swmd_ready.c src/bridge/swift/swmd_class.c src/bridge/swift/swmd_region.c src/bridge/swift/swmd_pack.c
ifdef PERF
RT += src/aot/perf.c
endif
RT += src/aot/aot_mapped_vm.c src/bridge/abi/ioreg.c src/loader/ids.c src/aot/aot_use.c src/translate/hostcpu.c src/aot/defs.c src/loader/machthread.c src/bridge/abi/apilayout.c
RT += src/bridge/swift/swiftvalue/Recipe.c src/bridge/swift/swiftvalue/Enum.c src/bridge/swift/swiftvalue/Common.c src/bridge/swift/swiftvalue/Aggregate.c
RT += src/bridge/swift/swiftvalue/NativeLeaf.c src/bridge/swift/swiftvalue/Tables.c src/bridge/swift/swiftvalue/Facts.c
RT_O := $(patsubst src/%.c,$(B)/%.o,$(RT)) $(B)/bridge_x86_64.o

# libhao.dylib holds the runtime; hao (CLI, kext launcher) and hao-stub (the
# x86_64 slice tools/hao-embed adds to arm64e-only programs) are front ends.
HAO_LIBDIR ?= /usr/lib/hao
FRONT_LD := -Wl,-rpath,@executable_path -Wl,-rpath,$(HAO_LIBDIR)
# Front ends get CFLAGS' warnings but no -g: they are linked straight from
# source (a debug map would name temporary objects), and front/stub.o is
# linked into every embedded program by tools/hao-embed.
FRONT_CFLAGS := $(ARCH) -O2 $(WARN)

.PHONY: image-scan all test check test-guest oracle unit aot forktest jitlocktest bridgetest async-contract-test fuzz fuzz-smoke catalog-gate
all: ## the shipped configuration in $(B); B=build-ts TEST_SWITCHES=1 for the test scripts
all: $(B)/libhaocore.a $(B)/libhao.dylib $(B)/hao $(B)/hao-stub $(B)/front/stub.o $(B)/libhao_codeid.a $(B)/libhao_swift_compat.dylib

.PHONY: help
help: ## this list
	@grep -hE '^[a-z-]+: ## ' $(MAKEFILE_LIST) | awk -F ': ## ' '{ printf "%-12s %s\n", $$1, $$2 }'

$(MIN_STAMP):
	@mkdir -p $(B)
	@rm -f $(B)/.macos-min-*
	@touch $@

$(B)/bridge_x86_64.o: src/bridge/abi/bridge_x86_64.S $(MIN_STAMP)
	$(CC) $(CFLAGS) -c $< -o $@

# Linked by hao and hao-stub (not inserted): its __interpose tuples apply
# process-wide and the main executable stays dyld image 0 (src/loader/process_identity.c).
# src/loader/oslog.c: guest os_log/os_signpost records composed in process (it says why).
$(B)/libhao_identity.dylib: src/loader/process_identity.c src/loader/oslog.c src/loader/native_bundle_identity.c include/hao/native_bundle.h include/hao/identity.h $(MIN_STAMP)
	$(CC) $(FRONT_CFLAGS) -Iinclude -dynamiclib -install_name @rpath/libhao_identity.dylib -o $@ src/loader/process_identity.c src/loader/oslog.c src/loader/native_bundle_identity.c -lobjc -Wl,-U,_hao_cli_routed_start_version
	codesign -s - -f $@

# Swift overlays are optional at runtime: do not link this into libhao or the
# front ends, which also run processes that never use Swift.
$(B)/libhao_swift_compat.dylib: src/bridge/swift/swift_compat.swift $(MIN_STAMP)
	xcrun swiftc -target x86_64-apple-macos$(MACOS_MIN) -O -emit-library -module-name HaoSwiftCompat -Xlinker -install_name -Xlinker @rpath/libhao_swift_compat.dylib -o $@ $<
	codesign -s - -f $@

# hao code runs in signal handlers on native threads that may hold the malloc
# locks, and dyld allocates a thread's __thread block on its first access:
# libhao must have no thread-local variables (pthread keys instead).
NO_TLV = @if otool -l $@ | grep -q __thread_vars; then \
	echo "$@: has thread-local variables (__thread_vars); use a pthread key (src/loader/macho.c, last_code_img)" >&2; \
	rm -f $@; exit 1; fi

$(B)/libhao.dylib: $(RT_O) $(B)/libhaocore.a
	$(CC) $(ARCH) -dynamiclib -install_name @rpath/libhao.dylib $(OSO) -o $@ $(RT_O) $(B)/libhaocore.a -lobjc -lffi
	$(NO_TLV)
	codesign -s - -f $@

$(B)/hao: src/front/cli.c $(B)/libhao.dylib $(B)/libhao_identity.dylib
	$(CC) $(FRONT_CFLAGS) -o $@ $< -L$(B) -lhao -lhao_identity $(FRONT_LD)
	codesign -s - -f --entitlements tools/hao.entitlements $@

# Object form for per-program stubs that carry the program's own data sections.
$(B)/front/stub.o: src/front/stub.c $(MIN_STAMP)
	@mkdir -p $(dir $@)
	$(CC) $(FRONT_CFLAGS) -c $< -o $@

# The code identity Security.framework gives listed stubs and re-signed native programs
# (include/hao/codeid.h): no libhao, for the image's x86_64 Security.framework to link.
CODEID_O := $(B)/codeid/code_identity.o $(B)/codeid/idlist.o
$(B)/codeid/%.o: src/loader/%.c include/hao/codeid.h include/hao/idlist.h $(MIN_STAMP)
	@mkdir -p $(dir $@)
	$(CC) $(FRONT_CFLAGS) -Iinclude $(REPRO) -c $< -o $@
$(B)/libhao_codeid.a: $(CODEID_O)
	rm -f $@ && libtool -static -o $@ $(CODEID_O)

# Unsigned: tools/hao-embed signs each copy with its program's identity.
$(B)/hao-stub: src/front/stub.c $(B)/libhao.dylib $(B)/libhao_identity.dylib $(MIN_STAMP)
	$(CC) $(FRONT_CFLAGS) -o $@ $< -L$(B) -lhao -lhao_identity -Wl,-rpath,$(HAO_LIBDIR) -Wl,-no_adhoc_codesign

$(B)/%.o: src/%.c $(SRC_INCS) $(MIN_STAMP)
	@mkdir -p $(dir $@)
	$(CC) $(CFLAGS) -c $< -o $@

$(B)/swmd_provider.o: $(SWMD_DIR)/hao/swmd_provider.c $(SWMD_DIR)/hao/swmd_provider.h $(MIN_STAMP)
	@mkdir -p $(dir $@)
	$(CC) $(CFLAGS) -c $< -o $@

# A native callee that throws unwinds through hao_cxxstr_call: its cleanup destroys the native strings.
$(B)/bridge/abi/cxxstr.o: src/bridge/abi/cxxstr.c $(SRC_INCS) $(MIN_STAMP)
	@mkdir -p $(dir $@)
	$(CC) $(CFLAGS) -fexceptions -c $< -o $@

$(B)/libhaocore.a: $(CORE_O)
	ar rcs $@ $^

$(B)/oracle-native: tests/oracle/native_arm64.c tests/oracle/record.h tests/oracle/fma_cases.h tests/oracle/known.h
	@mkdir -p $(B)
	$(CC) -arch arm64 -O1 -Wall -o $@ tests/oracle/native_arm64.c && codesign -s - -f $@

$(B)/oracle-check: tests/oracle/check.c tests/oracle/record.h tests/oracle/known.h $(B)/libhaocore.a $(B)/translate/jit.o $(B)/translate/stubs_oracle.o
	$(CC) $(CFLAGS) -o $@ $< $(B)/translate/jit.o $(B)/translate/stubs_oracle.o $(B)/libhaocore.a && codesign -s - -f $@

# Concurrency and memory-permission checks the record format cannot express:
# 16-byte LDP/STP/LDXP atomicity across threads, exclusives on read-only memory.
$(B)/oracle-atomic: tests/oracle/atomic16.c $(B)/libhaocore.a $(B)/translate/jit.o $(B)/translate/stubs_oracle.o
	$(CC) $(CFLAGS) -o $@ $< $(B)/translate/jit.o $(B)/translate/stubs_oracle.o $(B)/libhaocore.a -lpthread && codesign -s - -f $@

# Every mode runs; the target fails if any of them reports a failure. The
# simd records (AES, PMULL) are checked again with the JIT translating for no
# optional CPU feature (hao/cpufeat.h): the helper paths those lowerings skip.
ORACLE_N ?= 200000
ORACLE_MODES ?= dp simd mem block fma known reserved fmad regfwd
oracle: ## random instruction records, native arm64 vs hao (ORACLE_MODES, ORACLE_N)
oracle: $(B)/oracle-native $(B)/oracle-check $(B)/oracle-atomic
	@fail=0; for m in $(ORACLE_MODES); do \
	  timeout -s KILL 900 $(B)/oracle-native $(B)/oracle-$$m.bin $(ORACLE_N) 0x$$(date +%s)$$RANDOM $$m || fail=1; \
	  echo "== $$m"; timeout -s KILL 900 $(B)/oracle-check $(B)/oracle-$$m.bin --show 5 --bad $(B)/oracle_bad_$$m.txt || fail=1; \
	  if [ $$m = simd ]; then echo "== $$m (JIT without optional CPU features)"; \
	    timeout -s KILL 900 $(B)/oracle-check $(B)/oracle-$$m.bin --show 5 --bad $(B)/oracle_bad_$$m-cpu0.txt --cpu 0 || fail=1; fi; \
	done; \
	echo "== atomic"; timeout -s KILL 300 $(B)/oracle-atomic || fail=1; \
	exit $$fail

# The same oracle checks with the translator itself (interpreter, JIT, x86
# encoder: CORE, src/translate/jit.c) built under ASan and UBSan, objects in $(B)/asan.
# Any sanitizer report fails the target; reports are left in
# $(B)/asan/oracle-*.log. ORACLE_ASAN_N records per mode (default 20000).
ASAN_CFLAGS := $(filter-out -O2,$(CFLAGS)) -O1 -fsanitize=address,undefined -fno-omit-frame-pointer
ASAN_CORE_O := $(patsubst src/%.c,$(B)/asan/%.o,$(CORE) src/translate/jit.c src/translate/stubs_oracle.c)
ASAN_ENV    := ASAN_OPTIONS=symbolize=0:handle_segv=0:handle_sigbus=0:handle_sigill=0:handle_sigfpe=0:detect_leaks=0 \
               UBSAN_OPTIONS=print_stacktrace=1:halt_on_error=0
ORACLE_ASAN_N ?= 20000
$(B)/asan/%.o: src/%.c $(SRC_INCS) $(MIN_STAMP)
	@mkdir -p $(dir $@)
	$(CC) $(ASAN_CFLAGS) -c $< -o $@
$(B)/asan/oracle-check: tests/oracle/check.c tests/oracle/record.h tests/oracle/known.h $(ASAN_CORE_O)
	$(CC) $(ASAN_CFLAGS) -o $@ $< $(ASAN_CORE_O) && codesign -s - -f $@
$(B)/asan/oracle-atomic: tests/oracle/atomic16.c $(ASAN_CORE_O)
	$(CC) $(ASAN_CFLAGS) -o $@ $< $(ASAN_CORE_O) -lpthread && codesign -s - -f $@
.PHONY: oracle-asan
oracle-asan: ## the oracle with the translator under ASan and UBSan
oracle-asan: $(B)/oracle-native $(B)/asan/oracle-check $(B)/asan/oracle-atomic
	@fail=0; seed=0x$$(date +%s)$$RANDOM; echo "seed $$seed"; for m in $(ORACLE_MODES); do \
	  timeout -s KILL 900 $(B)/oracle-native $(B)/asan/oracle-$$m.bin $(ORACLE_ASAN_N) $$seed $$m || fail=1; \
	  echo "== $$m (asan)"; $(ASAN_ENV) timeout -s KILL 900 $(B)/asan/oracle-check $(B)/asan/oracle-$$m.bin --show 5 \
	    --bad $(B)/asan/oracle_bad_$$m.txt >$(B)/asan/oracle-$$m.log 2>&1 || fail=1; tail -3 $(B)/asan/oracle-$$m.log; \
	done; \
	echo "== atomic (asan)"; $(ASAN_ENV) ATOMIC16_SECONDS=10 timeout -s KILL 300 $(B)/asan/oracle-atomic >$(B)/asan/oracle-atomic.log 2>&1 || fail=1; \
	tail -3 $(B)/asan/oracle-atomic.log; \
	if grep -lE 'runtime error:|ERROR: AddressSanitizer' $(B)/asan/oracle-*.log; then echo "sanitizer reports in the logs above"; fail=1; fi; \
	exit $$fail

# Unit tests of the A64 immediate decoder, condition mapping and x8 input walk.
$(B)/test_imm_cond: tests/a64/test_imm_cond.c src/translate/a64_imm.c src/translate/a64_cond.c src/translate/a64_regs.c include/hao/a64_imm.h include/hao/a64_cond.h include/hao/a64_regs.h include/hao/cpu.h include/hao/x86.h $(MIN_STAMP)
	@mkdir -p $(B)
	$(CC) $(CFLAGS) -o $@ tests/a64/test_imm_cond.c src/translate/a64_imm.c src/translate/a64_cond.c src/translate/a64_regs.c && codesign -s - -f $@

# Unit test of the switch snapshot parser (src/aot/opts.c) with the tier rules.
$(B)/opts_test: tests/aot/opts_test.c $(B)/libhaocore.a
	$(CC) $(CFLAGS) -o $@ $< $(B)/libhaocore.a && codesign -s - -f $@

# Fork while other threads hold the JIT, thunk, signature, bridge, signal-disposition
# and name-index locks.
$(B)/test_fork: tests/host/fork.c $(B)/libhao.dylib
	$(CC) $(ARCH) -O1 -Iinclude -o $@ $< -L$(B) -lhao -Wl,-rpath,$(abspath $(B)) && codesign -s - -f $@

forktest: $(B)/test_fork
	timeout -s KILL 300 $(B)/test_fork 300 all

# The bridge plan table: capacity, lock-free reads while it grows, upgrades
# (tests/host/bridge.c).
$(B)/bridge-result-stack.o: tests/host/bridge-result-stack.s | $(B)
	$(CC) $(ARCH) -c -o $@ $<

$(B)/libbridge_result.dylib: tests/host/bridge-result.swift $(B)/bridge-result-stack.o | $(B)
	CLANG_MODULE_CACHE_PATH=$(abspath $(B))/module-cache swiftc -target x86_64-apple-macosx$(MACOS_MIN) -emit-library -Xlinker -install_name -Xlinker @rpath/libbridge_result.dylib -o $@ $< $(B)/bridge-result-stack.o

$(B)/test_bridge: tests/host/bridge.c $(B)/libhao.dylib $(B)/libbridge_result.dylib
	$(CC) $(ARCH) -O1 -Iinclude -o $@ $< -L$(B) -lbridge_result -lhao -Wl,-rpath,$(abspath $(B)) && codesign -s - -f $@

bridgetest: $(B)/test_bridge
	timeout -s KILL 120 $(B)/test_bridge

# Code cache and thunk areas: AOT load vs translation, signature thunks,
# cache exhaustion (tests/host/jitlock.c).
jitlocktest: $(B)/libhao.dylib $(B)/hao
	OUT=$(abspath $(B))/jitlock LIB=$(B) tests/host/jitlock.sh

# hao's growable maps (src/loader/gmap.c): capacity, lock-free reads while they grow, fork.
$(B)/test_gmap: tests/host/gmap.c src/loader/gmap.c include/hao/gmap.h $(MIN_STAMP)
	@mkdir -p $(B)
	$(CC) $(CFLAGS) -o $@ tests/host/gmap.c src/loader/gmap.c -lpthread && codesign -s - -f $@

# Native callback-call contracts (src/bridge/abi/native_callback.c): validation, binding by UUID and call site, lookups.
$(B)/test_native_callback: tests/host/native_callback.c src/bridge/abi/native_callback.c src/loader/gmap.c include/hao/native_callback.h include/hao/gmap.h include/hao/swift_reverse.h $(MIN_STAMP)
	@mkdir -p $(B)
	$(CC) $(CFLAGS) -o $@ tests/host/native_callback.c src/bridge/abi/native_callback.c src/loader/gmap.c && codesign -s - -f $@

# x86_64 instruction lengths and native stack-argument slots (src/translate/x86args.c): the packed-layout check.
$(B)/test_x86args: tests/host/x86args.c src/translate/x86args.c include/hao/x86args.h $(MIN_STAMP)
	@mkdir -p $(B)
	$(CC) $(CFLAGS) -o $@ tests/host/x86args.c src/translate/x86args.c && codesign -s - -f $@

# Unit test of the type-encoding layout and classification in src/abi.c.
$(B)/test_abi_layout: tests/abi/test_layout.m src/bridge/abi/abi.c $(wildcard include/hao/*.h) $(MIN_STAMP)
	@mkdir -p $(B)
	$(CC) $(CFLAGS) -Wno-unused-function -framework Foundation -o $@ tests/abi/test_layout.m && codesign -s - -f $@


# Unit test of the validating Mach-O loader (src/loader/macho.c), under ASan, on
# corrupted copies of the fuzz seeds.
$(B)/test_macho: tests/loader/test_macho.c src/loader/macho.c src/loader/code.c src/loader/libval.c include/hao/macho.h include/hao/code.h $(MIN_STAMP)
	@mkdir -p $(B)
	$(CC) $(ARCH) -std=gnu11 -O1 -g -Iinclude -fsanitize=address -fno-omit-frame-pointer $(REPRO) -o $@ tests/loader/test_macho.c src/loader/macho.c src/loader/code.c src/loader/libval.c && codesign -s - -f $@

# hao_images lookups on reader threads while loads, unloads and failed loads
# change the list (ASan).
$(B)/test_images: tests/loader/test_images.c src/loader/macho.c src/loader/code.c src/loader/libval.c include/hao/macho.h include/hao/code.h $(MIN_STAMP)
	@mkdir -p $(B)
	$(CC) $(ARCH) -std=gnu11 -O1 -g -Iinclude -fsanitize=address -fno-omit-frame-pointer $(REPRO) -o $@ tests/loader/test_images.c src/loader/macho.c src/loader/code.c src/loader/libval.c && codesign -s - -f $@

# The carried-section reader of libhao_identity (src/loader/process_identity.c), under
# ASan, on crafted guest files.
$(B)/test_identity: tests/loader/test_identity.c src/loader/process_identity.c src/loader/oslog.c src/loader/native_bundle_identity.c include/hao/identity.h include/hao/native_bundle.h $(MIN_STAMP)
	@mkdir -p $(B)
	$(CC) $(ARCH) -std=gnu11 -O1 -g -Iinclude -fsanitize=address -fno-omit-frame-pointer $(REPRO) -o $@ tests/loader/test_identity.c src/loader/oslog.c src/loader/native_bundle_identity.c -lobjc -Wl,-U,_hao_cli_routed_start_version && codesign -s - -f $@

# Unit test of the interface-unit parser (src/bridge/abi/ifunit.c), under ASan/UBSan: one
# corruption per rule and every single-bit edit of the fuzz seeds.
$(B)/test_ifunit: tests/loader/test_ifunit.c src/bridge/abi/ifunit.c src/aot/aot_policy.c src/translate/cpufeat.c include/hao/bridge.h include/hao/aot.h $(MIN_STAMP)
	@mkdir -p $(B)
	$(CC) $(ARCH) -std=gnu11 -O1 -g -Iinclude -fsanitize=address,undefined -fno-sanitize-recover=all -fno-omit-frame-pointer $(REPRO) -o $@ tests/loader/test_ifunit.c src/bridge/abi/ifunit.c src/aot/aot_policy.c src/translate/cpufeat.c && codesign -s - -f $@

$(B)/test_helper_descriptor: tests/aot/helper_descriptor.c $(B)/translate/jit.o $(B)/translate/stubs_oracle.o $(B)/libhaocore.a
	$(CC) $(CFLAGS) -o $@ $< $(B)/translate/jit.o $(B)/translate/stubs_oracle.o $(B)/libhaocore.a
	codesign -s - -f $@

# Only the unit build counts descriptor helper routing, including declines
# whose result bits happen to equal the inadmissible inline attempt.
$(B)/jit-vector.o: src/translate/jit.c $(SRC_INCS) $(MIN_STAMP)
	@mkdir -p $(B)
	$(CC) $(CFLAGS) -Da64_exec_helper=jit_vector_helper -c $< -o $@

# Translated vector FP, shifts and structure loads/stores against the interpreter.
$(B)/test_jit_vector: tests/aot/jit_vector.c tests/oracle/fma_cases.h tests/oracle/fma16_cases.h $(B)/jit-vector.o $(B)/translate/stubs_oracle.o $(B)/libhaocore.a
	$(CC) $(CFLAGS) -o $@ $< $(B)/jit-vector.o $(B)/translate/stubs_oracle.o $(B)/libhaocore.a
	codesign -s - -f $@

$(B)/test_round16: tests/aot/round16.c $(B)/libhaocore.a
	$(CC) $(CFLAGS) -o $@ $< $(B)/libhaocore.a && codesign -s - -f $@

$(B)/test_ioreg: tests/host/ioreg.c src/bridge/abi/ioreg.c $(MIN_STAMP)
	$(CC) $(CFLAGS) -framework CoreFoundation -o $@ $< && codesign -s - -f $@

$(B)/test_swmd_provider: tests/host/swmd_provider.c $(SWMD_DIR)/hao/swmd_provider.c $(SWMD_DIR)/hao/swmd_provider.h $(MIN_STAMP)
	$(CC) $(CFLAGS) -o $@ $< $(SWMD_DIR)/hao/swmd_provider.c
	codesign -s - -f $@

$(B)/test_swmd_region: tests/host/swmd_region.c src/bridge/swift/swmd_region.c $(SWMD_DIR)/hao/swmd_region.h $(MIN_STAMP)
	$(CC) $(CFLAGS) -o $@ $< src/bridge/swift/swmd_region.c
	codesign -s - -f $@

$(B)/test_swmd_admit: tests/host/swmd_admit.c src/bridge/swift/swmd_admit.c src/bridge/swift/swmd_admit.h $(SWMD_DIR)/hao/swmd_provider.c $(SWMD_DIR)/hao/swmd_provider.h $(SWMD_DIR)/hao/swmd_graph.h $(SWMD_DIR)/hao/swmd.h $(MIN_STAMP)
	$(CC) $(CFLAGS) -o $@ $< src/bridge/swift/swmd_admit.c $(SWMD_DIR)/hao/swmd_provider.c
	codesign -s - -f $@

$(B)/test_swmd_late: tests/host/swmd_late.c src/bridge/swift/swmd_admit.c src/bridge/swift/swmd_admit.h src/bridge/swift/swmd_ready.c src/bridge/swift/swmd_ready.h $(SWMD_DIR)/hao/swmd_provider.c src/bridge/swift/swmd_pack.c src/bridge/swift/swmd_pack.h $(SWMD_DIR)/hao/swmd_provider.h $(SWMD_DIR)/hao/swmd_graph.h $(MIN_STAMP)
	$(CC) $(CFLAGS) -o $@ $< src/bridge/swift/swmd_admit.c src/bridge/swift/swmd_ready.c $(SWMD_DIR)/hao/swmd_provider.c src/bridge/swift/swmd_pack.c
	codesign -s - -f $@

# The admission fixture against the real Swift runtime, built and run for
# both architectures (x86_64 under Rosetta on an Apple silicon host).
SWIFT_LIB = $(shell xcrun --show-sdk-path)/usr/lib/swift
SWMD_REAL_SRC := tests/host/swmd_real.c tests/host/swmd_real_prod.c tests/host/swmd_real.swift tests/host/swmd_real_other.swift tests/host/swmd_real_c.h tests/host/swmd_real_data.c src/bridge/swift/swmd_admit.c src/bridge/swift/swmd_admit.h src/bridge/swift/swmd_ready.c src/bridge/swift/swmd_ready.h $(SWMD_DIR)/hao/swmd_provider.c src/bridge/swift/swmd_runtime.c src/bridge/swift/swmd_graph_runtime.inc src/bridge/swift/swmd_graph.c src/bridge/swift/swmd.c src/bridge/swift/swmd_region.c src/bridge/swift/swmd_pack.c src/bridge/swift/swmd_pack.h src/bridge/swift/swmd_class.c src/bridge/swift/swmd_class.h $(SWMD_DIR)/hao/swmd_provider.h $(SWMD_DIR)/hao/swmd_graph.h
$(B)/swmd_real/%/test_swmd_real: $(SWMD_REAL_SRC) $(MIN_STAMP)
	mkdir -p $(@D)
	CLANG_MODULE_CACHE_PATH=$(abspath $(B))/module-cache xcrun swiftc -target $*-apple-macos$(MACOS_MIN) -O -emit-library -module-name SwmdReal -import-objc-header tests/host/swmd_real_c.h -Xlinker -install_name -Xlinker @rpath/libswmd_real.dylib -o $(@D)/libswmd_real.dylib tests/host/swmd_real.swift
	CLANG_MODULE_CACHE_PATH=$(abspath $(B))/module-cache xcrun swiftc -target $*-apple-macos$(MACOS_MIN) -O -emit-library -module-name SwmdRealOther -import-objc-header tests/host/swmd_real_c.h -Xlinker -install_name -Xlinker @rpath/libswmd_real_other.dylib -o $(@D)/libswmd_real_other.dylib tests/host/swmd_real_other.swift
	xcrun clang -arch $* -mmacosx-version-min=$(MACOS_MIN) -O2 -dynamiclib -install_name @rpath/libswmd_real_data.dylib -o $(@D)/libswmd_real_data.dylib tests/host/swmd_real_data.c -L$(SWIFT_LIB) -lswiftCore -lobjc
	xcrun clang -arch $* -mmacosx-version-min=$(MACOS_MIN) -O2 -dynamiclib -DSWMD_REAL_POINTER_ONLY -install_name @rpath/libswmd_real_hook.dylib -o $(@D)/libswmd_real_hook.dylib tests/host/swmd_real_data.c
	xcrun clang -arch $* -mmacosx-version-min=$(MACOS_MIN) -O2 -dynamiclib -DSWMD_REAL_SYMBOLS -install_name @rpath/libswmd_real_sym.dylib -o $(@D)/libswmd_real_sym.dylib tests/host/swmd_real_data.c
	xcrun clang -arch $* -mmacosx-version-min=$(MACOS_MIN) -O2 -Wall -Wextra -Wno-unused-parameter -Wno-missing-field-initializers -Iinclude -I$(SWMD_DIR) $(SRC_INC) -o $@ tests/host/swmd_real.c tests/host/swmd_real_prod.c src/bridge/swift/swmd_admit.c src/bridge/swift/swmd_ready.c $(SWMD_DIR)/hao/swmd_provider.c src/bridge/swift/swmd_graph.c src/bridge/swift/swmd.c src/bridge/swift/swmd_region.c src/bridge/swift/swmd_pack.c src/bridge/swift/swmd_class.c -lobjc -L$(@D) -lswmd_real -lswmd_real_other -lswmd_real_data -lswmd_real_hook -L$(SWIFT_LIB) -lswiftCore -Wl,-rpath,@executable_path
	codesign -s - -f $(@D)/libswmd_real.dylib $(@D)/libswmd_real_other.dylib $(@D)/libswmd_real_data.dylib $(@D)/libswmd_real_hook.dylib $(@D)/libswmd_real_sym.dylib $@

# Prebuilt generic class records against the real Swift runtime: the checker on
# instantiations libswiftCore makes (and mutants, and refused kinds), then those
# records registered with Objective-C, published through Swift's
# prespecialization hook and used (tests/host/swmd_class.sh), for both
# architectures (x86_64 under Rosetta on an Apple silicon host).
# The library is an input of two targets: keep it.
.PRECIOUS: $(B)/swmd_class/%/libswmd_class.dylib
SWMD_CLASS_CC = xcrun clang -arch $* -mmacosx-version-min=$(MACOS_MIN) -O2 -Wall -Wextra -Wno-unused-parameter -Wno-missing-field-initializers
$(B)/swmd_class/%/libswmd_class.dylib: tests/host/swmd_class.swift $(MIN_STAMP)
	@mkdir -p $(@D)
	CLANG_MODULE_CACHE_PATH=$(abspath $(B))/module-cache xcrun swiftc -target $*-apple-macos$(MACOS_MIN) -O -emit-library -module-name SwmdClass -Xlinker -install_name -Xlinker @rpath/libswmd_class.dylib -o $@ $<
	codesign -f -s - $@
$(B)/swmd_class/%/test_swmd_class: tests/host/swmd_class.c src/bridge/swift/swmd_class.c src/bridge/swift/swmd_class.h $(B)/swmd_class/%/libswmd_class.dylib
	$(SWMD_CLASS_CC) -o $@ tests/host/swmd_class.c src/bridge/swift/swmd_class.c -lobjc -L$(@D) -lswmd_class -Wl,-rpath,@executable_path -L$(SWIFT_LIB) -lswiftCore -Wl,-rpath,/usr/lib/swift
	codesign -f -s - $@
$(B)/swmd_class/%/libswmd_class_publish.dylib: tests/host/swmd_class_publish.c src/bridge/swift/swmd_class.c src/bridge/swift/swmd_class.h $(B)/swmd_class/%/libswmd_class.dylib
	$(SWMD_CLASS_CC) -dynamiclib -o $@ tests/host/swmd_class_publish.c src/bridge/swift/swmd_class.c -lobjc -L$(@D) -lswmd_class -Wl,-rpath,@loader_path -L$(SWIFT_LIB) -lswiftCore -Wl,-rpath,/usr/lib/swift
	codesign -f -s - $@
test_swmd_class: $(B)/swmd_class/arm64/test_swmd_class $(B)/swmd_class/arm64/libswmd_class_publish.dylib $(B)/swmd_class/x86_64/test_swmd_class $(B)/swmd_class/x86_64/libswmd_class_publish.dylib
	timeout -s KILL 60 sh tests/host/swmd_class.sh $(B)/swmd_class/arm64
	timeout -s KILL 120 sh tests/host/swmd_class.sh $(B)/swmd_class/x86_64

# Parameter-pack records through the runtime's own graph code and the real
# Swift runtime (tests/host/swmd_packs.c); the prespecializations data is
# swmd_real's.
SWMD_PACKS_SRC := tests/host/swmd_packs.c tests/host/swmd_packs.swift tests/host/swmd_real_data.c src/bridge/swift/swmd_admit.c src/bridge/swift/swmd_admit.h src/bridge/swift/swmd_ready.c src/bridge/swift/swmd_ready.h $(SWMD_DIR)/hao/swmd_provider.c src/bridge/swift/swmd_runtime.c src/bridge/swift/swmd_graph_runtime.inc src/bridge/swift/swmd_graph.c src/bridge/swift/swmd.c src/bridge/swift/swmd_region.c src/bridge/swift/swmd_pack.c src/bridge/swift/swmd_pack.h src/bridge/swift/swmd_class.c src/bridge/swift/swmd_class.h $(SWMD_DIR)/hao/swmd_provider.h $(SWMD_DIR)/hao/swmd_graph.h
$(B)/swmd_packs/%/test_swmd_packs: $(SWMD_PACKS_SRC) $(MIN_STAMP)
	mkdir -p $(@D)
	CLANG_MODULE_CACHE_PATH=$(abspath $(B))/module-cache xcrun swiftc -target $*-apple-macos$(MACOS_MIN) -O -emit-library -module-name SwmdPack -Xlinker -install_name -Xlinker @rpath/libswmd_packs.dylib -o $(@D)/libswmd_packs.dylib tests/host/swmd_packs.swift
	xcrun clang -arch $* -mmacosx-version-min=$(MACOS_MIN) -O2 -dynamiclib -install_name @rpath/libswmd_real_data.dylib -o $(@D)/libswmd_real_data.dylib tests/host/swmd_real_data.c -L$(SWIFT_LIB) -lswiftCore -lobjc
	xcrun clang -arch $* -mmacosx-version-min=$(MACOS_MIN) -O2 -dynamiclib -DSWMD_REAL_POINTER_ONLY -install_name @rpath/libswmd_real_hook.dylib -o $(@D)/libswmd_real_hook.dylib tests/host/swmd_real_data.c
	xcrun clang -arch $* -mmacosx-version-min=$(MACOS_MIN) -O2 -Wall -Wextra -Wno-unused-parameter -Wno-missing-field-initializers -Iinclude -I$(SWMD_DIR) $(SRC_INC) -o $@ tests/host/swmd_packs.c src/bridge/swift/swmd_admit.c src/bridge/swift/swmd_ready.c $(SWMD_DIR)/hao/swmd_provider.c src/bridge/swift/swmd_graph.c src/bridge/swift/swmd.c src/bridge/swift/swmd_region.c src/bridge/swift/swmd_pack.c src/bridge/swift/swmd_class.c -lobjc -L$(@D) -lswmd_packs -lswmd_real_data -lswmd_real_hook -L$(SWIFT_LIB) -lswiftCore -Wl,-rpath,@executable_path
	codesign -s - -f $(@D)/libswmd_packs.dylib $(@D)/libswmd_real_data.dylib $(@D)/libswmd_real_hook.dylib $@

$(B)/test_swmd_graph: tests/host/swmd_graph.c src/bridge/swift/swmd_graph.c src/bridge/swift/swmd.c $(SWMD_DIR)/hao/swmd_graph.h $(MIN_STAMP)
	$(CC) $(CFLAGS) -o $@ $< src/bridge/swift/swmd_graph.c src/bridge/swift/swmd.c
	codesign -s - -f $@

unit: test_swmd_class $(B)/test_swmd_region $(B)/test_swmd_admit $(B)/test_swmd_late $(B)/swmd_real/arm64/test_swmd_real $(B)/swmd_real/x86_64/test_swmd_real $(B)/swmd_packs/arm64/test_swmd_packs $(B)/swmd_packs/x86_64/test_swmd_packs $(B)/test_swmd_graph $(B)/test_swmd_provider $(B)/test_round16 $(B)/test_helper_descriptor $(B)/test_jit_vector $(B)/test_imm_cond $(B)/opts_test $(B)/test_abi_layout $(B)/test_macho $(B)/test_images $(B)/test_identity $(B)/test_ifunit $(B)/test_gmap $(B)/test_x86args $(B)/test_ioreg $(B)/test_native_callback
	timeout -s KILL 30 $(B)/test_swmd_graph
	timeout -s KILL 30 $(B)/test_swmd_provider
	timeout -s KILL 30 $(B)/test_swmd_admit
	timeout -s KILL 30 $(B)/test_swmd_late
	timeout -s KILL 300 $(B)/swmd_real/arm64/test_swmd_real
	timeout -s KILL 300 $(B)/swmd_real/x86_64/test_swmd_real
	timeout -s KILL 300 $(B)/swmd_packs/arm64/test_swmd_packs
	timeout -s KILL 300 $(B)/swmd_packs/x86_64/test_swmd_packs
	timeout -s KILL 30 $(B)/test_swmd_region
	timeout -s KILL 30 $(B)/test_ioreg
	timeout -s KILL 120 $(B)/test_round16
	timeout -s KILL 90 $(B)/test_helper_descriptor
	timeout -s KILL 240 $(B)/test_jit_vector
	$(B)/test_imm_cond
	timeout -s KILL 120 $(B)/test_gmap
	timeout -s KILL 30 $(B)/test_native_callback
	timeout -s KILL 60 $(B)/test_x86args
	$(B)/test_abi_layout
	$(B)/opts_test
	@mkdir -p $(B)/loader-test
	$(B)/test_macho tests/fuzz/corpus/macho $(B)/loader-test
	$(B)/test_images tests/fuzz/corpus/macho $(B)/loader-test
	$(B)/test_identity $(B)/loader-test
	$(B)/test_ifunit tests/fuzz/corpus/ifunit

# AOT cache trust and format checks, plus the policy unit test
# (tests/aot/run.sh; scratch in AOT_OUT, which it empties first).
AOT_OUT ?= $(B)/aot-test
aot: all
	OUT=$(abspath $(AOT_OUT)) HAO=$(abspath $(B))/hao B=$(abspath $(B)) tests/aot/run.sh

# The checks an x86_64 shared cache with prespecialized Swift metadata must pass before hao runs on it
# (docs/swift-metadata.md): make catalog-gate CACHE=DIR [BASE_CACHE=DIR [ACCEPT_EDITS=RECIPE.json]] [UNITS=DIR]
catalog-gate:
	@test -n "$(CACHE)" || { echo 'catalog-gate: CACHE=dyld directory or dyld_shared_cache_x86_64 needed' >&2; exit 2; }
	python3.14 -I -B tools/hao_catalog_gate.py "$(CACHE)" $(if $(BASE_CACHE),--base-cache "$(BASE_CACHE)") $(if $(UNITS),--units "$(UNITS)") $(if $(ACCEPT_EDITS),--accept-edits "$(ACCEPT_EDITS)")

async-contract-test: all
	python3.14 tests/host/async_package.py --build $(B)

$(B)/test_ioreg_guest: tests/guest/ioreg.c $(MIN_STAMP)
	$(CC) -arch arm64 -O2 -Wall -Wextra -framework IOKit -framework CoreFoundation -o $@ $<
	codesign -s - -f $@

.PHONY: ioregtest
ioregtest: all $(B)/test_ioreg_guest
	timeout -s KILL 30 $(B)/test_swmd_graph
	timeout -s KILL 30 $(B)/test_swmd_provider
	timeout -s KILL 30 $(B)/test_swmd_admit
	timeout -s KILL 30 $(B)/test_swmd_region
	timeout -s KILL 30 $(B)/test_ioreg_guest
	timeout -s KILL 30 $(B)/hao $(B)/test_ioreg_guest
	timeout -s KILL 30 $(B)/hao --interp $(B)/test_ioreg_guest

$(B)/test_spawn_shape: tests/spawn-pref/attr-shape.c src/loader/spawn_pref.h $(B)/libhao.dylib $(B)/libhao_identity.dylib
	$(CC) $(CFLAGS) -o $@ $< -L$(B) -lhao -lhao_identity -Wl,-rpath,@executable_path
	codesign -s - -f $@

.PHONY: spawn-pref-test
spawn-pref-test: all $(B)/test_spawn_shape
	tests/spawn-pref/check.sh $(abspath $(B))

test: ## quick gate: unit, oracle, AOT and host tests, the x86 encoder
test: spawn-pref-test companion-test jit-arena-test wx-cow-test stub-follow-test unit oracle aot bridgetest async-contract-test legacy-dyld-test indexed-mulhigh-test forktest jitlocktest ioregtest
	tools/check_x86.sh
	python3.14 -I -B tests/host/fork_locks.py

# Every other test script that runs unattended on a development host
# (tests/check.list), in parallel (CHECK_J jobs), each with a
# timeout and a private output directory; fails on any failure or on a skip
# tests/expected-skips.txt does not list. `make check` is the full gate.
CHECK_J ?= 8
test-guest: ## every entry of tests/check.list (tests/check.sh --list; a TEST_SWITCHES=1 build)
test-guest: all $(FUZZERS)
	B=$(abspath $(B)) J=$(CHECK_J) tests/check.sh
# The guest scripts exercise test-only switches, so the gate runs them on a
# TEST_SWITCHES build in its own directory; the default build stays as shipped.
# oracle-asan (the oracle checks under ASan and UBSan) is part of the gate and
# not of `make test`: it builds the translator a second time.
.PHONY: mapped-aot-test
ifndef TEST_SWITCHES
mapped-aot-test:
	$(MAKE) B=$(B)-ts TEST_SWITCHES=1 mapped-aot-test
else
mapped-aot-test: all
	OUT=$(abspath $(B))/mapped-admission B=$(abspath $(B)) tests/aot/mapped_admission.sh
	OUT=$(abspath $(B))/mapped-differential B=$(abspath $(B)) tests/aot/mapped.sh
	OUT=$(abspath $(B))/mapped-combined B=$(abspath $(B)) tests/aot/combined.sh
	OUT=$(abspath $(B))/mapped-cached-access B=$(abspath $(B)) tests/aot/cached_access.sh
endif

.PHONY: perfcount-test
perfcount-test: ## the measurement build's counters against known crossings (PERF=1, in $(B)-perf)
ifndef PERF
perfcount-test:
	$(MAKE) B=$(B)-perf PERF=1 perfcount-test
else
perfcount-test: all
	HAO="$(abspath $(B))/hao" tests/guest/perfcount.sh
endif

check: ## the gate for a runtime change: test, oracle-asan, test-guest and mapped-aot-test in $(B)-ts, perfcount-test in $(B)-perf
check: test
	$(MAKE) oracle-asan
	$(MAKE) perfcount-test
	$(MAKE) B=$(B)-ts TEST_SWITCHES=1 test-guest mapped-aot-test

# Fuzzing (tests/fuzz/README.md): ASan + trace-pc-guard targets driven by
# tests/fuzz/driver.c (the toolchain has no libFuzzer runtime). `make fuzz`
# builds them; tests/fuzz/run.sh runs them; `make fuzz-smoke` replays the seed
# corpus and runs each target briefly (FUZZ_TIME seconds each, default 20).
FUZZ_CFLAGS := $(ARCH) -std=gnu11 -O1 -g -Iinclude $(SRC_INC) -fsanitize=address -fno-omit-frame-pointer $(REPRO)
FUZZ_COV    := -fsanitize-coverage=trace-pc-guard
FUZZERS     := $(B)/fuzz/fuzz_macho $(B)/fuzz/fuzz_typeenc $(B)/fuzz/fuzz_codesig $(B)/fuzz/fuzz_ifunit
FUZZ_TIME   ?= 20
$(B)/fuzz/driver.o: tests/fuzz/driver.c $(MIN_STAMP)
	@mkdir -p $(dir $@)
	$(CC) $(FUZZ_CFLAGS) -c $< -o $@
$(B)/fuzz/fuzz_macho: tests/fuzz/fuzz_macho.c src/loader/macho.c src/loader/code.c src/loader/libval.c include/hao/macho.h include/hao/code.h $(B)/fuzz/driver.o
	$(CC) $(FUZZ_CFLAGS) $(FUZZ_COV) -o $@ tests/fuzz/fuzz_macho.c src/loader/macho.c src/loader/code.c src/loader/libval.c $(B)/fuzz/driver.o && codesign -s - -f $@
$(B)/fuzz/fuzz_typeenc: tests/fuzz/fuzz_typeenc.c src/bridge/abi/abi.c $(wildcard include/hao/*.h) $(B)/fuzz/driver.o
	$(CC) $(FUZZ_CFLAGS) $(FUZZ_COV) -fsanitize=undefined -fno-sanitize-recover=all -Wno-unused-function -o $@ tests/fuzz/fuzz_typeenc.c $(B)/fuzz/driver.o && codesign -s - -f $@
$(B)/fuzz/fuzz_codesig: tests/fuzz/fuzz_codesig.c src/loader/libval.c $(wildcard include/hao/*.h) $(B)/fuzz/driver.o
	$(CC) $(FUZZ_CFLAGS) $(FUZZ_COV) -fsanitize=undefined -fno-sanitize-recover=all -Wno-unused-function -o $@ tests/fuzz/fuzz_codesig.c $(B)/fuzz/driver.o && codesign -s - -f $@
$(B)/fuzz/fuzz_ifunit: tests/fuzz/fuzz_ifunit.c src/bridge/abi/ifunit.c src/aot/aot_policy.c src/translate/cpufeat.c include/hao/bridge.h include/hao/aot.h $(B)/fuzz/driver.o
	$(CC) $(FUZZ_CFLAGS) $(FUZZ_COV) -fsanitize=undefined -fno-sanitize-recover=all -o $@ tests/fuzz/fuzz_ifunit.c src/bridge/abi/ifunit.c src/aot/aot_policy.c src/translate/cpufeat.c $(B)/fuzz/driver.o && codesign -s - -f $@
fuzz: $(FUZZERS)
fuzz-smoke: ## replay the fuzz seeds, then run each parser fuzzer FUZZ_TIME seconds
fuzz-smoke: $(FUZZERS)
	B=$(B) FUZZ_TIME=$(FUZZ_TIME) tests/fuzz/run.sh

# Host testing: a stub that finds libhao in build/ (not for images).
$(B)/hao-stub-dev: src/front/stub.c $(B)/libhao.dylib $(MIN_STAMP)
	$(CC) $(FRONT_CFLAGS) -o $@ $< -L$(B) -lhao -Wl,-rpath,$(abspath $(B)) -Wl,-no_adhoc_codesign

# Swift callback islands share the bounded VM-hole allocator.
$(B)/bridge/swift/swiftmeta.o: src/loader/near_map.h

$(B)/bridge/swift/swiftvalue/%.o: CFLAGS += -DHAO_SWIFT_VALUE_RUNTIME

# Optional local extensions: a makefile fragment named by HAO_EXTRA_MK (unset by default).
ifdef HAO_EXTRA_MK
include $(HAO_EXTRA_MK)
endif

# Own native ARM/x86/JIT/interpreter/AOT comparisons of legacy dyld pointer streams.
.PHONY: legacy-dyld-test
legacy-dyld-test: all
	HAO=$(abspath $(B))/hao OUT=$(abspath $(B))/legacy-fixups python3.14 -I tests/guest/legacy-fixups/run.py

# Signed indexed saturating multiply-high values, aliases, upper clearing and QC.
.PHONY: indexed-mulhigh-test
indexed-mulhigh-test: all
	HAO=$(abspath $(B))/hao OUT=$(abspath $(B))/indexed-mulhigh python3.14 -I tests/guest/indexed-mulhigh/run.py

# ARM-only launchd jobs of a mounted system image: no refusal the baseline runtime lacks (needs ROOT and BASELINE)
image-scan: $(B)/hao
	OUT=$(or $(SCAN_OUT),$(B)/image-scan) tests/image/launchd-scan.sh $(ROOT) $(abspath $(B)/hao) $(BASELINE)

.PHONY: wx-cow-test
wx-cow-test: $(B)/libhao.dylib $(B)/hao $(B)/libhao_identity.dylib
	OUT=$(abspath $(B))/wx-cow LIB=$(B) tests/host/wx-cow.sh

.PHONY: stub-follow-test
stub-follow-test: $(B)/libhao.dylib
	OUT=$(abspath $(B))/stub-follow LIB=$(B) tests/host/stubfollow.sh

.PHONY: jit-arena-test
jit-arena-test: $(B)/libhao.dylib $(B)/hao
	OUT=$(abspath $(B))/jit-arena LIB=$(B) tests/host/jit-arena.sh

.PHONY: companion-test
companion-test: all
	python3.14 -I -B tests/host/companions.py $(abspath $(B))
