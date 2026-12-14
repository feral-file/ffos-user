import struct,sys
b=open('/sys/class/drm/card1/device/gpu_metrics','rb').read()
size,fmt,content=struct.unpack_from('<HBB',b,0)
print('size',size,'rev',fmt,content,'len',len(b))
# gpu_metrics_v2_2 / v2_3 layout (drivers/gpu/drm/amd/include/kgd_pp_interface.h)
o=4
def rd(f):
    global o
    v=struct.unpack_from('<'+f,b,o); o+=struct.calcsize('<'+f); return v
print('temp_gfx,soc',rd('HH')); print('temp_core',rd('8H')); print('temp_l3',rd('2H'))
print('avg gfx_act, mm_act',rd('HH')); print('system_clock_counter',rd('Q'))
print('avg socket_power,cpu_power,soc_power,gfx_power',rd('4H')); print('avg core_power',rd('8H'))
print('avg gfxclk,socclk,uclk,fclk,vclk,dclk',rd('6H'))
print('cur gfxclk,socclk,uclk,fclk,vclk,dclk',rd('6H')); print('cur coreclk',rd('8H')); print('cur l3clk',rd('2H'))
print('throttle_status',hex(rd('I')[0])); print('fan_pwm',rd('H')); print('padding',rd('3H'))
if content>=2: print('indep_throttle_status',hex(rd('Q')[0]))
if content>=3: print('avg temp gfx,soc',rd('HH'),'core',rd('8H'),'l3',rd('2H'))
