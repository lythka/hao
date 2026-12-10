#!/usr/bin/env python3
"""Original argv[0] handoff: native ARM oracle and headless CLI routing harness.
The host harness emulates HaoExec's discarded argv[0]; hardware tests exercise
actual kernel routing separately.
"""
import os
from pathlib import Path
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parents[2]
OUT = Path(os.environ.get('OUT', tempfile.mkdtemp(prefix='hao-argv0-'))).resolve()
HAO = Path(os.environ.get('HAO', ROOT / 'build/hao')).resolve()
OUT.mkdir(parents=True, exist_ok=True)


def run(args, **kwargs):
    return subprocess.run(list(map(str, args)), timeout=60, check=True, **kwargs)


def build(source, name, arch, extra=()):
    p = OUT / name
    run(['clang', '-arch', arch, '-O1', OUT / source, *extra, '-o', p])
    run(['codesign', '-f', '-s', '-', p], capture_output=True)
    return p


(OUT / 'child.c').write_text(r'''
#include <crt_externs.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
static int init_ok;
static char initial_name[256];
__attribute__((constructor)) static void init(void) {
 char **a=*_NSGetArgv();
 snprintf(initial_name,sizeof initial_name,"%s",a[0]);
 init_ok=*_NSGetArgc()==3 && !strcmp(a[1],"one") && !strcmp(a[2],"two words");
}
int main(int argc, char **argv) {
 printf("argc=%d argv0=[%s] args=%s/%s init=%d vector=%d clean=%d marker=%s\n",argc,argv[0],argv[1],argv[2],init_ok && !strcmp(initial_name,argv[0]),
  *_NSGetArgv()==argv && *_NSGetArgc()==argc,
  !getenv("HAO_ROUTED_PATH") && !getenv("HAO_ROUTED_ARGV0"),getenv("MARKER") ?: "absent");
 return 0;
}
''')
(OUT / 'route.c').write_text(r'''
#include <errno.h>
#include <limits.h>
#include <stdio.h>
#include <spawn.h>
#include <stdlib.h>
#include <string.h>
#include <sys/mman.h>
#include <sys/wait.h>
#include <unistd.h>
extern char **hao_identity_exec_env2(const char *, char *const *, char *const *, size_t *);
int main(int argc,char **argv) {
 if(argc != 6) return 2;
 char *child[]={argv[3],"one","two words",NULL};
 char *full[]={"MARKER=present", "HAO_ROUTED_PATH=stale", "HAO_ROUTED_ARGV0=bad1", "HAO_ROUTED_ARGV0=bad2", NULL};
 char *empty[]={NULL};
 char **source=!strcmp(argv[4],"empty") ? empty : full;
 if(!strcmp(argv[5],"oversize")) {
  child[0]=malloc(ARG_MAX+1);if(!child[0])return 9;
  memset(child[0],'x',ARG_MAX);child[0][ARG_MAX]=0;
 }
 size_t len=0; errno=EDOM;
 char **env=hao_identity_exec_env2(argv[2],child,source,&len);
 if(!strcmp(argv[5],"oversize")) {
  int want=E2BIG;
  return env==MAP_FAILED && errno==want ? 0 : 10;
 }
 if(errno!=EDOM || env==MAP_FAILED) return 3;
 if(!strcmp(argv[5],"unchanged")) {
  if(env) { munmap(env,len); return 4; }
  puts("unchanged"); return 0;
 }
 if(!env) return 5;
 int paths=0,args=0;
 for(char **p=env;*p;p++) {
  paths += !strncmp(*p,"HAO_ROUTED_PATH=",strlen("HAO_ROUTED_PATH="));
  args += !strncmp(*p,"HAO_ROUTED_ARGV0=",strlen("HAO_ROUTED_ARGV0="));
 }
 if(paths!=1 || args!=1) return 6;
 char *routed[]={argv[1],"--",argv[2],"one","two words",NULL};
 pid_t pid; int r=posix_spawn(&pid,argv[1],NULL,NULL,routed,env);
 munmap(env,len);
 if(r) return r;
 int status; if(waitpid(pid,&status,0)<0) return 7;
 return WIFEXITED(status) ? WEXITSTATUS(status) : 8;
}
''')
arm = build('child.c', 'child.arm64', 'arm64')
guest = build('child.c', 'child.arm64e', 'arm64e')
native = build('child.c', 'child.x86_64', 'x86_64')
route = build('route.c', 'route', 'x86_64', ['-L' + str(HAO.parent), '-lhao_identity', '-Wl,-rpath,' + str(HAO.parent)])
fat = OUT / 'child.fat'
run(['lipo', '-create', arm, guest, '-output', fat])
run(['codesign', '-f', '-s', '-', fat], capture_output=True)
for arg0 in ['holding tank probe', '', '--not-an-option', 'a/b = c']:
    for envkind in ['empty', 'full']:
        reference = run([arg0, 'one', 'two words'], executable=arm,
                        env={} if envkind == 'empty' else {'MARKER': 'present'}, capture_output=True, text=True).stdout
        for target in [guest, fat]:
            result = run([route, HAO, target, arg0, envkind, 'route'], capture_output=True, text=True)
            assert result.stdout == reference, (arg0, envkind, result.stdout, reference)
            print(repr(arg0), envkind, target.name, 'PASS')
for target in [native, '/bin/sh', OUT / 'absent']:
    assert run([route, HAO, target, 'custom', 'full', 'unchanged'], capture_output=True, text=True).stdout == 'unchanged\n'
    print('negative', Path(target).name, 'PASS')
# Mismatched/forged handoff cannot select another executable or survive into guest main.
result = run([HAO, guest, 'one', 'two words'], env={**os.environ,
    'HAO_ROUTED_PATH': str(arm), 'HAO_ROUTED_ARGV0': 'wrong'}, capture_output=True, text=True)
assert 'argv0=[' + str(guest) + ']' in result.stdout and 'clean=1' in result.stdout, result.stdout
print('mismatched handoff PASS')

for mode in ['oversize']:
    run([route, HAO, guest, 'custom', 'empty', mode], capture_output=True)
    print(mode, 'fails explicitly PASS')
