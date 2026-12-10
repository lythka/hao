#!/usr/bin/env python3
"""Native initializers observe routed children before guest initialization."""
import os
from pathlib import Path
import plistlib
import runpy
import shutil
import subprocess

# Build the shared argument fixtures and run their native oracle first.
f = runpy.run_path(str(Path(__file__).with_name('routed-argv0.py')))
OUT, HAO, run, build = (f[k] for k in ['OUT', 'HAO', 'run', 'build'])
(OUT / 'Info.plist').write_bytes(plistlib.dumps({'CFBundleIdentifier': 'org.hao.routed-start-probe'}))
extra = ['-Wl,-sectcreate,__TEXT,__info_plist,' + str(OUT / 'Info.plist')]
arm = build('child.c', 'early.arm64', 'arm64', extra)
guest = build('child.c', 'early.arm64e', 'arm64e', extra)
(OUT / 'observer.c').write_text(r'''
#include <crt_externs.h>
#include <mach-o/dyld.h>
#include <mach-o/getsect.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <pthread.h>
#include <stdatomic.h>
#include <sched.h>
#include <sys/wait.h>
#include <unistd.h>
static atomic_int fork_started;
/* This hook can precede libcoreservices initialization. Its native atfork
 * handler dereferences an unset callback there; exercise the kernel fork
 * transition directly, without calling unrelated uninitialized handlers. */
extern pid_t __fork(void);
static void *fork_query(void *unused) {
 pid_t p=__fork();
 if(p==0) {
  int n=*_NSGetArgc(); char **a=*_NSGetArgv();
  const char *expected=getenv("HAO_ROUTED_ARGV0");
  _exit(n==3 && expected && !strcmp(a[0],expected) && !strcmp(a[2],"two words") ? 0 : 81);
 }
 int status=0;
 if(p<0 || waitpid(p,&status,0)!=p || !WIFEXITED(status) || WEXITSTATUS(status)) { fprintf(stderr,"fork probe pid=%d status=%d\n",p,status); abort(); }
 return NULL;
}
static char *observe_realpath(const char *path,char *resolved) {
 const char *mode=getenv("TEST_FORK_START");
 const char *expected=getenv("EXPECTED_PROGRAM");
 if(mode && !strcmp(mode,"YES") && expected && !strcmp(path,expected) && !atomic_exchange(&fork_started,1)) {
  pthread_t t;
  if(pthread_create(&t,NULL,fork_query,NULL)) abort();
  pthread_join(t,NULL);
  fputs("fork during snapshot PASS\n",stderr);
 }
 return realpath(path,resolved);
}
__attribute__((used,section("__DATA,__interpose")))
static const struct { const void *replacement,*original; } intercept = {observe_realpath,realpath};
static atomic_int ready, go;
static char first_args[16][256];
static int first_counts[16];
static void *query(void *v) {
 size_t i=(size_t)v;
 atomic_fetch_add(&ready,1);
 while(!atomic_load(&go)) sched_yield();
 first_counts[i]=*_NSGetArgc();
 snprintf(first_args[i],sizeof first_args[i],"%s",(*_NSGetArgv())[0]);
 return NULL;
}
__attribute__((constructor)) static void observe(void) {
 /* Race the first argument query before path/section APIs or our constructor. */
 pthread_t threads[16];
 for(size_t i=0;i<16;i++) if(pthread_create(&threads[i],NULL,query,(void *)i)) abort();
 while(atomic_load(&ready)!=16) sched_yield();
 atomic_store(&go,1);
 for(size_t i=0;i<16;i++) pthread_join(threads[i],NULL);
 int argc=*_NSGetArgc(); char **argv=*_NSGetArgv();
 char arg[256]; snprintf(arg,sizeof arg,"%s",argc?argv[0]:"(none)");
 for(size_t i=0;i<16;i++) if(first_counts[i]!=argc || strcmp(first_args[i],arg)) abort();
 char name[256];snprintf(name,sizeof name,"%s",getprogname());
 char path[4096];uint32_t n=sizeof path;
 int path_ok=!_NSGetExecutablePath(path,&n) && getenv("EXPECTED_PROGRAM") && !strcmp(path,getenv("EXPECTED_PROGRAM"));
 unsigned long size=0;const unsigned char *info=getsectiondata((const struct mach_header_64 *)_NSGetMachExecuteHeader(),"__TEXT","__info_plist",&size);
 int marker=info && memmem(info,size,"org.hao.routed-start-probe",sizeof "org.hao.routed-start-probe"-1)!=NULL;
 const char *expected=getenv("EXPECTED_PROGRAM"); const char *base=expected?strrchr(expected,'/'):NULL;
 printf("native-init argc=%d argv0=[%s] name=%d path=%d marker=%d\n",argc,arg,base && !strcmp(name,base+1),path_ok,marker);
 fflush(stdout);
}
''')
observer = OUT / 'libEarlyObserver.dylib'
run(['clang', '-arch', 'arm64', '-arch', 'arm64e', '-arch', 'x86_64', '-dynamiclib',
     OUT / 'observer.c', '-o', observer])
run(['codesign', '-f', '-s', '-', observer], capture_output=True)
(OUT / 'invoke.c').write_text(r'''
#include <errno.h>
#include <stdio.h>
#include <spawn.h>
#include <stdlib.h>
#include <sys/mman.h>
#include <sys/wait.h>
#include <unistd.h>
extern char **hao_identity_exec_env2(const char *,char *const *,char *const *,size_t *);
int main(int argc,char **argv) {
 if(argc!=5)return 2;
 char insert[8192],expected[8192];
 snprintf(insert,sizeof insert,"DYLD_INSERT_LIBRARIES=%s",argv[4]);
 snprintf(expected,sizeof expected,"EXPECTED_PROGRAM=%s",argv[2]);
 char *source[]={insert,expected,"HAO_EXEC_FLAGS=u",getenv("TEST_FORK_START") ? "TEST_FORK_START=YES" : "TEST_FORK_START=NO",NULL};
 char *child[]={argv[3],"one","two words",NULL};
 size_t len=0;char **env=hao_identity_exec_env2(argv[2],child,source,&len);
 if(!env || env==MAP_FAILED)return 3;
 char *args[]={argv[1],"--",argv[2],"one","two words",NULL};
 pid_t pid;int r=posix_spawn(&pid,argv[1],NULL,NULL,args,env);munmap(env,len);
 if(r)return r;
 int status;if(waitpid(pid,&status,0)<0)return 4;
 return WIFEXITED(status)?WEXITSTATUS(status):5;
}
''')
invoke = build('invoke.c', 'invoke', 'x86_64', ['-L' + str(HAO.parent), '-lhao_identity', '-Wl,-rpath,' + str(HAO.parent)])
for arg0 in ['child mode', '', 'a/b', '--child']:
    reference = run([arg0, 'one', 'two words'], executable=arm,
                    env={'DYLD_INSERT_LIBRARIES': str(observer), 'EXPECTED_PROGRAM': str(arm)},
                    capture_output=True, text=True).stdout
    result = run([invoke, HAO, guest, arg0, observer], capture_output=True, text=True)
    (OUT / ('early-' + str(len(arg0)) + '.txt')).write_text(result.stdout + result.stderr)
    assert result.stdout == reference, (arg0, reference, result.stdout)
    assert result.stdout.count('native-init ') == 1 and 'path=1 marker=1' in result.stdout, result.stdout
    print('one exec with early native observer', repr(arg0), 'PASS')
# Fork from another thread while realpath holds an incomplete startup snapshot.
result = run([invoke, HAO, guest, 'fork child', observer],
             env={**os.environ, 'TEST_FORK_START': 'YES'}, capture_output=True, text=True)
(OUT / 'early-fork.txt').write_text(result.stdout + result.stderr)
assert 'fork during snapshot PASS' in result.stderr and 'clean=1' in result.stdout, result
print('fork during incomplete native startup PASS')
# An ordinary two-stage CLI remains available without a matching handoff.
result = run([HAO, guest, 'one', 'two words'], env={**os.environ,
    'DYLD_INSERT_LIBRARIES': str(observer), 'EXPECTED_PROGRAM': str(guest),
    'HAO_ROUTED_PATH': str(arm), 'HAO_ROUTED_ARGV0': 'stale'}, capture_output=True, text=True)
assert result.stdout.count('native-init ') == 2 and 'clean=1' in result.stdout, result.stdout
print('stale handoff uses two stages PASS')
# A carried argument cannot authorize unsigned, modified or privileged code.
unsigned = OUT / 'early.unsigned'
shutil.copy2(guest, unsigned)
run(['codesign', '--remove-signature', unsigned], capture_output=True)
tampered = OUT / 'early.tampered'
shutil.copy2(guest, tampered)
data = bytearray(tampered.read_bytes()); at = data.index(b'two words'); data[at] = ord('T'); tampered.write_bytes(data)
entitled = OUT / 'early.entitled'
shutil.copy2(guest, entitled)
(OUT / 'entitlements.plist').write_bytes(plistlib.dumps({'com.apple.private.security.no-container': True}))
run(['codesign', '-f', '-s', '-', '--entitlements', OUT / 'entitlements.plist', entitled], capture_output=True)
for path in [unsigned, tampered, entitled]:
    result = subprocess.run(list(map(str, [invoke, HAO, path, 'child mode', observer])), timeout=60, capture_output=True, text=True)
    (OUT / (path.name + '.txt')).write_text(result.stdout + result.stderr)
    assert result.returncode == 126 and '\nargc=' not in result.stdout, (path, result.returncode, result.stdout, result.stderr)
    print(path.name, 'refused PASS')
