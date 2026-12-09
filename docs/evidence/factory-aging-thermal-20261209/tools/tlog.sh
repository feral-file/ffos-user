#!/bin/bash
# 1 Hz thermal logger (run as root). CSV to stdout.
H=/sys/class/hwmon; G=/sys/class/drm/card1/device
for d in $H/hwmon*; do case "$(cat $d/name)" in k10temp) K=$d;; amdgpu) A=$d;; nvme) N=$d;; spd5118) S=$d;; esac; done
R=/sys/class/powercap/intel-rapl:0/energy_uj
echo "t,tctl,gpu,nvme,dimm,ppt_w,rapl_w,sclk_mhz,gpu_busy,vcn_busy,f_avg,f_max,cpu_util,tag"
pe=$(cat $R); read -r _ a b c d e f g _ < /proc/stat; pt=$((a+b+c+d+e+f+g)); pi=$((d+e)); t0=$(date +%s.%N); pn=$t0
while sleep 1; do
  now=$(date +%s.%N); e2=$(cat $R); read -r _ a b c d e f g _ < /proc/stat; tt=$((a+b+c+d+e+f+g)); ii=$((d+e))
  fr=$(cat /sys/devices/system/cpu/cpu*/cpufreq/scaling_cur_freq | awk '{s+=$1; if($1>m)m=$1} END{printf "%d,%d", s/NR/1000, m/1000}')
  awk -v t="$now" -v t0="$t0" -v pn="$pn" -v e2="$e2" -v pe="$pe" -v tt="$tt" -v pt="$pt" -v ii="$ii" -v pi="$pi" \
    -v k="$(cat $K/temp1_input)" -v ga="$(cat $A/temp1_input)" -v n="$(cat $N/temp1_input)" -v s="$(cat $S/temp1_input)" \
    -v p="$(cat $A/power1_input)" -v sc="$(cat $A/freq1_input)" -v gb="$(cat $G/gpu_busy_percent)" -v vb="$(cat $G/vcn_busy_percent 2>/dev/null)" \
    -v fr="$fr" -v tag="$(cat /tmp/tlog.tag 2>/dev/null)" 'BEGIN{de=e2-pe; if(de<0)de=0; printf "%.0f,%.1f,%.0f,%.1f,%.1f,%.1f,%.1f,%d,%d,%d,%s,%.0f,%s\n", t-t0,k/1000,ga/1000,n/1000,s/1000,p/1e6,de/1e6/(t-pn),sc/1e6,gb,vb,fr,100*(1-(ii-pi)/(tt-pt)),tag}'
  pe=$e2; pt=$tt; pi=$ii; pn=$now
done
