import re,collections,sys,bisect
L=[]
for l in open(sys.argv[1]):
    m=re.search(r'\[(\d+)\].{7}\s*([\d.]+): (\w+): (.*)',l)
    if m: L.append((float(m.group(2)),int(m.group(1)),m.group(3),m.group(4)))
seg=[];state=None;t0=None
for t,c,e,x in L:
    ns=None
    if e=='kvm_entry': ns='g'
    elif e=='kvm_exit': ns='l1'
    elif e=='sched_switch': ns='off' if re.search(r'prev_comm=vcpu\d+ prev_pid=%s'%sys.argv[2],x) else 'l1'
    else: continue
    if state: seg.append((t0,t,state))
    state=ns;t0=t
st=[s[0] for s in seg];best=(0,0)
for i,s in enumerate(seg):
    if s[2]!='g':continue
    w1=s[0]+3;j=bisect.bisect_left(st,w1);g=sum(min(x[1],w1)-x[0] for x in seg[i:j] if x[2]=='g')
    if g>best[0]:best=(g,s[0])
w0=best[1];w1=w0+3
tot=collections.Counter()
for a,b,s in seg:
    if b<w0 or a>w1: continue
    tot[s]+=min(b,w1)-max(a,w0)
print("3s spin window: in-guest %.0f ms, L1 %.0f ms, off-cpu %.0f ms"%(tot['g']*1e3,tot['l1']*1e3,tot['off']*1e3))
ms=[t for t,c,e,x in L if e=='kvm_exit' and 'MSR_WRITE' in x and w0<=t<=w1]
gaps=sorted([(b-a,a,b) for a,b in zip(ms,ms[1:])],reverse=True)[:5]
for g,a,b in gaps:
    sub=[(max(x,a),min(y,b),s) for x,y,s in seg if y>a and x<b]
    c=collections.Counter();[c.update({s:y-x}) for x,y,s in sub]
    rips=collections.Counter(re.search(r'rip (\S+)',x).group(1) for t,_,e,x in L if a<t<b and e=='kvm_exit')
    print("no-tick gap %.1f ms: in-guest %.1f off %.1f L1 %.1f rips %s"%(g*1e3,c['g']*1e3,c['off']*1e3,c['l1']*1e3,dict(rips.most_common(3))))
