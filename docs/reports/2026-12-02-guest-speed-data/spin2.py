import time,sys,os
# spin gap vs own L-scheduler run_delay: the rest is time the vCPU under us was not running (hypervisor below)
N=float(sys.argv[1]) if len(sys.argv)>1 else 3
def sd(): r,d,c=open('/proc/self/schedstat').read().split(); return int(d)/1e6,int(c)
d0,c0=sd()
g=[];e=time.perf_counter()+N;p=time.perf_counter()
while True:
  t=time.perf_counter()
  if t-p>0.0002: g.append((t-p)*1000)
  p=t
  if t>e: break
d1,c1=sd()
g.sort();print("spin %gs: gaps>0.2ms n %d total %.1f ms max %.2f | own run_delay %.1f ms slices %d => unexplained %.1f ms"%(N,len(g),sum(g),g[-1] if g else 0,d1-d0,c1-c0,sum(g)-(d1-d0)))
