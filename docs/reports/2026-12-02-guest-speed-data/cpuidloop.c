// cpuid in a loop with a short sleep between batches: an exit-heavy neighbour with no process creation
#include <cpuid.h>
#include <unistd.h>
#include <stdlib.h>
int main(int c,char**v){int batch=c>1?atoi(v[1]):2000;unsigned a,b,cc,d;for(;;){for(int i=0;i<batch;i++)__cpuid(0,a,b,cc,d);usleep(5000);}}
