// guest-speed microbench: cost of cpuid (always exits), rdtsc, clock_gettime, getpid, and an x2APIC-free IPI proxy (sched_yield across threads is not measured)
#define _GNU_SOURCE
#include <stdio.h>
#include <stdlib.h>
#include <time.h>
#include <unistd.h>
#include <sys/syscall.h>
#include <sys/wait.h>
#include <cpuid.h>
#include <x86intrin.h>
static double now(){struct timespec t;clock_gettime(CLOCK_MONOTONIC,&t);return t.tv_sec*1e9+t.tv_nsec;}
static int cmp(const void*a,const void*b){double x=*(double*)a,y=*(double*)b;return x<y?-1:x>y;}
static void rep(const char*n,double*v,int k){qsort(v,k,sizeof(double),cmp);printf("MB %-10s n %d min %.2f p50 %.2f p99 %.2f max %.2f us\n",n,k,v[0]/1e3,v[k/2]/1e3,v[k*99/100]/1e3,v[k-1]/1e3);}
int main(){
 enum{K=20000};static double v[K];unsigned a,b,c,d;
 for(int i=0;i<K;i++){double t=now();__cpuid(0,a,b,c,d);v[i]=now()-t;} rep("cpuid",v,K);
 for(int i=0;i<K;i++){double t=now();for(int j=0;j<100;j++)__rdtsc();v[i]=(now()-t)/100;} rep("rdtsc",v,K);
 for(int i=0;i<K;i++){double t=now();now();v[i]=now()-t;} rep("clock_get",v,K);
 for(int i=0;i<K;i++){double t=now();syscall(SYS_getpid);v[i]=now()-t;} rep("syscall",v,K);
 for(int i=0;i<300;i++){double t=now();pid_t p=fork();if(!p){execl("/bin/true","true",(char*)0);_exit(1);}waitpid(p,0,0);v[i]=now()-t;} rep("fork+exec",v,300);
 for(int i=0;i<2000;i++){double t=now();pid_t p=fork();if(!p)_exit(0);waitpid(p,0,0);v[i]=now()-t;} rep("fork",v,2000);
 return 0;}
