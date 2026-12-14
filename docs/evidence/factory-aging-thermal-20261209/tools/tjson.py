import struct,time,json,os,collections
G='/sys/class/drm/card1/device/gpu_metrics'
hist=collections.deque(maxlen=61); tag0=None; t_tag=time.time(); peak=0; thermal_hits=0; was=False
while True:
    time.sleep(1)
    try:
        row=open('/tmp/tlog.csv').readlines()[-1].strip().split(',')
        t,tctl,gpu,nvme,dimm,ppt,rapl,sclk,gbusy,vcn,favg,fmax,util=row[:13]; tag=open('/tmp/tlog.tag').read().strip()
        b=open(G,'rb').read()
        cores=[x/100 for x in struct.unpack_from('<8H',b,8)]
        sock,_,socr,vdd=struct.unpack_from('<4H',b,40); cp=sum(struct.unpack_from('<8H',b,48))/1000
        thr,=struct.unpack_from('<I',b,108)
        if tag!=tag0: tag0=tag; t_tag=time.time(); hist.clear(); peak=0
        hot=max(cores+[float(tctl)]); peak=max(peak,hot); hist.append(float(tctl))
        slope=(hist[-1]-hist[0])/(len(hist)-1)*60 if len(hist)>10 else 0
        names=['SPL','fPPT','sPPT','sPPT-APU','THM-CORE','THM-GFX','THM-SOC','TDC-VDD','TDC-SOC','PROCHOT-CPU','PROCHOT-GFX','EDC-CPU','EDC-GFX']
        on=[n for i,n in enumerate(names) if thr>>i&1]; th=bool(thr&0x670)
        if th and not was: thermal_hits+=1
        was=th
        el=int(time.time()-t_tag)
        lines=[
          '%s   %d:%02d in this load'%(tag,el//60,el%60),
          'SoC power  %5.1f W of 30   cores %4.1f W   GPU ~%4.1f W   rest %3.1f W'%(float(rapl),cp,max(0,vdd/1000-cp),socr/1000),
          'Hottest    %5.1f C (peak %.1f)   %4.1f C under the 95 C limit   Tctl %+.1f C/min'%(hot,peak,95-hot,slope),
          'Cores      '+' '.join('%.0f'%c for c in cores)+' C   GPU %s C'%gpu,
          'Board      DIMM %s C   NVMe %s C'%(dimm,nvme),
          'CPU        %s MHz   %s %% busy      GPU %s MHz   %s %% busy   video decode %s %%'%(favg,util,sclk,gbusy,vcn),
          'Limiter    %s   (%s)   thermal-wall hits %d'%(' '.join(on) or 'none','THERMAL' if th else 'power cap' if on else 'free',thermal_hits),
        ]
        j=dict(tag=tag,tctl=tctl,gpu=gpu,nvme=nvme,dimm=dimm,w=rapl,thr=hex(thr),lines=lines)
        open('/tmp/stress/t.json.tmp','w').write(json.dumps(j)); os.replace('/tmp/stress/t.json.tmp','/tmp/stress/t.json')
    except Exception as e: pass
