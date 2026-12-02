import time,sys,os
cpu=int(sys.argv[1]); os.sched_setaffinity(0,{cpu}); N=3
def sd(): r,d,c=open('/proc/self/schedstat').read().split(); return int(d)/1e6
time.sleep(0.5)
s=time.time(); d0=sd()
g=[];e=time.perf_counter()+N;p=time.perf_counter()
while True:
  t=time.perf_counter()
  if t-p>0.0002: g.append((t-p)*1000)
  p=t
  if t>e: break
d1=sd(); en=time.time()
print("PIN vcpu%d start %d end %d gaps n %d total %.1f ms max %.2f own_delay %.1f"%(cpu,s*1000,en*1000,len(g),sum(g),max(g) if g else 0,d1-d0))
