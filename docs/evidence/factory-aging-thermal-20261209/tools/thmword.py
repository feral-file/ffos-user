# Bench test: does the SoC firmware hold Tctl at its thermal limit?
# A-B-A under a fixed 16-thread CPU load: limit 90 C (as shipped), 70 C, 90 C.
# The limit is written with SMU request 0x19 on the MP1 mailbox (what
# `ryzenadj --tctl-temp` sends on this family) and always written back.
import os, struct, time, subprocess, re, sys, glob
fd=os.open('/sys/bus/pci/devices/0000:00:00.0/config',os.O_RDWR)
RSMU=(0x3B10A20,0x3B10A80,0x3B10A88); MP1=(0x3B10528,0x3B10564,0x3B10998)
def rd(a):
    os.pwrite(fd,struct.pack('<I',a),0xB8); return struct.unpack('<I',os.pread(fd,4,0xBC))[0]
def wr(a,v):
    os.pwrite(fd,struct.pack('<I',a),0xB8); os.pwrite(fd,struct.pack('<I',v),0xBC)
def smu(box,cmd,args=()):
    MSG,RSP,ARG=box; a=list(args)+[0]*(6-len(args)); wr(RSP,0)
    for i,v in enumerate(a): wr(ARG+4*i,v)
    wr(MSG,cmd)
    for _ in range(3000):
        r=rd(RSP)
        if r: break
        time.sleep(0.001)
    return r,[rd(ARG+4*i) for i in range(6)]
r,o=smu(RSMU,0x66); ADDR=o[0]|(o[1]<<32)
def table():
    smu(RSMU,0x65,[3]); time.sleep(0.05)
    subprocess.run(['dmesg','-C'])
    subprocess.run(['insmod','/tmp/pmmod/pmread.ko','addr=%d'%ADDR],capture_output=True)
    out=subprocess.run(['dmesg'],capture_output=True,text=True).stdout
    w=[]
    for l in out.splitlines():
        m=re.search(r'pmread: [0-9a-f]+: (.*)',l)
        if m: w+=[int(x,16) for x in m.group(1).split()]
    return [struct.unpack('<f',struct.pack('<I',x))[0] for x in w]
LIM=[0,2,4,6,8,10,12,14,16,18,20]   # indexes of the limit fields (0x00..0x50 step 8)
def limits(f): return [round(f[i],2) for i in LIM]
GM=glob.glob('/sys/class/drm/card*/device/gpu_metrics')[0]
def sample(tag,t0):
    b=open(GM,'rb').read()
    thr=struct.unpack_from('<I',b,108)[0]; sock=struct.unpack_from('<H',b,40)[0]/1000
    tctl=int(open('/sys/class/hwmon/hwmon2/temp1_input').read())/1000
    dimm=int(open('/sys/class/hwmon/hwmon3/temp1_input').read())/1000
    fr=[int(open(p).read()) for p in glob.glob('/sys/devices/system/cpu/cpu*/cpufreq/scaling_cur_freq')]
    print('%4d,%s,%.1f,%.1f,%.1f,0x%x,%d'%(time.time()-t0,tag,tctl,dimm,sock,thr,sum(fr)/len(fr)/1000),flush=True)
def set_tctl(v):
    r,_=smu(MP1,0x19,[v]); return r
import collections
def burst(tag,secs,hz=50):
    c=collections.Counter(); n=0; end=time.time()+secs
    while time.time()<end:
        b=open(GM,'rb').read(); c[struct.unpack_from('<I',b,108)[0]]+=1; n+=1; time.sleep(1/hz)
    tctl=int(open('/sys/class/hwmon/hwmon2/temp1_input').read())/1000
    print('# burst',tag,'n',n,'tctl',tctl,{hex(k):v for k,v in sorted(c.items())},flush=True)
def dump(tag):
    f=table(); print('# table',tag,' '.join('%.2f'%x for x in f[:64]),flush=True)
print('# pp_features:',open(glob.glob('/sys/class/drm/card*/device/pp_features')[0]).read().replace('\n',' | ') if glob.glob('/sys/class/drm/card*/device/pp_features') else 'none',flush=True)
before=table(); L0=limits(before)
if abs(before[16]-90)>0.5: sys.exit('# unexpected starting limit, stopping')
load=[subprocess.Popen(['sha256sum','/dev/zero'],stdout=subprocess.DEVNULL) for _ in range(16)]
try:
    time.sleep(25); dump('A-limit90'); burst('A-limit90',10)
    set_tctl(70); time.sleep(12); f=table()
    if abs(f[16]-70)>0.5: print('# limit did not change',flush=True); raise SystemExit
    dump('B-limit70'); burst('B-limit70',15); dump('B-limit70-later')
    # also a limit low enough that the firmware must cut hard
    set_tctl(60); time.sleep(12); dump('B2-limit60'); burst('B2-limit60',15)
finally:
    set_tctl(90); time.sleep(1); f=table(); print('# restored, limits',limits(f),'same as before:',limits(f)==L0,flush=True)
    time.sleep(8); burst('C-limit90',6)
    for p in load: p.kill()
