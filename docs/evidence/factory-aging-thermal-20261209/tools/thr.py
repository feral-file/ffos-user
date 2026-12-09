import struct,time
p='/sys/class/drm/card1/device/gpu_metrics'
t0=time.time()
print('t,thr,tgfx,tsoc,tcore_max,sock_w,gfx_w,coreclk',flush=True)
while True:
    b=open(p,'rb').read()
    tg,ts=struct.unpack_from('<HH',b,4); tc=struct.unpack_from('<8H',b,8)
    sp,cp,so,gp=struct.unpack_from('<4H',b,40); ck=struct.unpack_from('<8H',b,88)
    thr,=struct.unpack_from('<I',b,108)
    print('%d,0x%x,%.1f,%.1f,%.1f,%.1f,%.1f,%d'%(time.time()-t0,thr,tg/100,ts/100,max(tc)/100,sp/1000,gp/1000,sum(ck)/8),flush=True)
    time.sleep(1)
