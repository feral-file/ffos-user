import os, struct, time, subprocess, re
fd=os.open('/sys/bus/pci/devices/0000:00:00.0/config',os.O_RDWR)
MSG,RSP,ARG=0x3B10A20,0x3B10A80,0x3B10A88
def rd(a):
    os.pwrite(fd,struct.pack('<I',a),0xB8); return struct.unpack('<I',os.pread(fd,4,0xBC))[0]
def wr(a,v):
    os.pwrite(fd,struct.pack('<I',a),0xB8); os.pwrite(fd,struct.pack('<I',v),0xBC)
def smu(cmd,args=()):
    a=list(args)+[0]*(6-len(args)); wr(RSP,0)
    for i,v in enumerate(a): wr(ARG+4*i,v)
    wr(MSG,cmd)
    for _ in range(2000):
        r=rd(RSP)
        if r: break
        time.sleep(0.001)
    return r,[rd(ARG+4*i) for i in range(6)]
r,o=smu(0x66); addr=o[0]|(o[1]<<32); print('addr',hex(addr),'rsp',r)
names={0x0:'STAPM limit W',0x4:'STAPM value',0x8:'fast PPT limit W',0xC:'fast PPT value',0x10:'slow PPT limit W',0x14:'slow PPT value',0x18:'APU slow limit W',0x1C:'APU slow value',0x20:'VRM cur limit A',0x24:'VRM cur',0x28:'VRM SoC limit A',0x2C:'VRM SoC cur',0x30:'VRM max limit A',0x34:'VRM max',0x38:'VRM SoC max limit',0x3C:'VRM SoC max',0x40:'THM limit core C',0x44:'THM value core',0x48:'(0x48)',0x4C:'(0x4c)',0x50:'(0x50)',0x54:'(0x54)',0x58:'APU skin limit C',0x5C:'APU skin value',0x60:'dGPU skin limit',0x64:'dGPU skin value'}
for n in range(3):
    r,_=smu(0x65,[3]); time.sleep(0.05)
    subprocess.run(['dmesg','-C'])
    subprocess.run(['insmod','/tmp/pmmod/pmread.ko','addr=%d'%addr],capture_output=True)
    out=subprocess.run(['dmesg'],capture_output=True,text=True).stdout
    words=[]
    for l in out.splitlines():
        m=re.search(r'pmread: [0-9a-f]+: (.*)',l)
        if m: words+= [int(w,16) for w in m.group(1).split()]
    f=[struct.unpack('<f',struct.pack('<I',w))[0] for w in words]
    tctl=int(open('/sys/class/hwmon/hwmon2/temp1_input').read())/1000
    if n==0:
        print('refresh rsp',r,'words',len(words))
        for i,v in enumerate(f): print('  0x%02x %-20s %10.3f'%(i*4,names.get(i*4,''),v))
    else: print('again: thm %.1f/%.1f fast %.1f/%.1f slow %.1f/%.1f stapm %.1f/%.1f k10temp %.1f'%(f[16],f[17],f[2],f[3],f[4],f[5],f[0],f[1],tctl))
    time.sleep(1.5)
