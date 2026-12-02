/* Authored CLI for native ARM versus real HaoExec routing on Intel. */
#include <crt_externs.h>
#include <errno.h>
#include <mach-o/dyld.h>
#include <spawn.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/wait.h>
#include <unistd.h>
extern int __mac_execve(char *, char **, char **, void *);
static int rawexec(const char *p,char **a,char **e) {
 register long x0 __asm__("x0")=(long)p, x1 __asm__("x1")=(long)a, x2 __asm__("x2")=(long)e;
 register long x16 __asm__("x16")=59;
 __asm__ volatile("svc #0x80" : "+r"(x0) : "r"(x1),"r"(x2),"r"(x16) : "memory","cc");
 return (int)x0;
}
int main(int argc,char **argv) {
 if(argc>1 && !strcmp(argv[1],"child")) {
  printf("argv0=[%s] tail=%s clean=%d env=%s vector=%d\n",argv[0],argv[2],!getenv("HAO_ROUTED_PATH")&&!getenv("HAO_ROUTED_ARGV0"),getenv("MARKER") ?: "absent",*_NSGetArgv()==argv);
  return 0;
 }
 char path[4096]; uint32_t n=sizeof path; if(_NSGetExecutablePath(path,&n))return 2;
 char *env[]={"MARKER=child",NULL}, *empty[]={NULL};
 for(int mode=0;mode<4;mode++) for(int blank=0;blank<2;blank++) {
  fflush(stdout); char *args[]={blank?"":"holding tank probe","child","two words",NULL};
  pid_t pid; int r;
  if(!mode) {r=posix_spawn(&pid,path,NULL,NULL,args,blank?empty:env);if(r)return r;}
  else {pid=fork();if(pid<0)return 3;if(!pid){
    if(mode==1) r=execve(path,args,blank?empty:env);
    else if(mode==2) r=__mac_execve(path,args,blank?empty:env,NULL);
    else r=rawexec(path,args,blank?empty:env);
    _exit(r?90:91);
  }}
  int st;if(waitpid(pid,&st,0)<0)return 4;
  printf("mode=%d empty=%d status=%d\n",mode,blank,WIFEXITED(st)?WEXITSTATUS(st):-1);
 }
}
