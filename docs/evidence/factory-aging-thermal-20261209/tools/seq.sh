#!/bin/bash
# seq.sh: each load until Tctl and DIMM stop moving, then the next. Summary in /tmp/seq.txt.
# Settled: the mean of the last 30 s differs from the mean of the 30 s before the last 90 s by
# < 0.3 C on both, after MIN seconds; MAX caps a load that never settles.
MIN=180 MAX=720
show() { # <tag> <query>
  echo "$1" > /tmp/tlog.tag
  systemctl --user stop "stressscreen*" 2>/dev/null; sleep 3; systemctl --user reset-failed 2>/dev/null; rm -rf /tmp/stress-profile
  systemd-run --user --unit="stressscreen-$1-$SECONDS" --collect -E XDG_RUNTIME_DIR=/run/user/1000 -E AMD_DEBUG=nodcc \
    cage -s -- /home/feralfile/ffd-dev/usr/lib/feral-display/feral-display --cef "--ffos-start-url=http://127.0.0.1:8181/index.html?$2" --no-sandbox \
    --autoplay-policy=no-user-gesture-required --ozone-platform=wayland \
    --enable-features=UseOzonePlatform,VaapiVideoDecoder,VaapiIgnoreDriverChecks,Vulkan,DefaultANGLEVulkan,VulkanFromANGLE \
    --user-data-dir=/tmp/stress-profile --remote-debugging-port=9333 >/dev/null 2>&1
}
settle() { # <tag>
  local t0=$SECONDS d
  while sleep 10; do
    d=$(awk -F, -v tag="$1" '$14==tag { n++; tc[n]=$2; dm[n]=$5 } END { if (n<130) { print "wait"; exit }
      for(i=n-29;i<=n;i++){a+=tc[i]; b+=dm[i]} for(i=n-119;i<=n-90;i++){c+=tc[i]; e+=dm[i]}
      x=(a-c)/30; y=(b-e)/30; if (x<0.3 && x>-0.3 && y<0.3 && y>-0.3) print "ok"; else print "moving" }' /tmp/tlog.csv)
    [ $((SECONDS - t0)) -ge $MIN ] && [ "$d" = ok ] && break
    [ $((SECONDS - t0)) -ge $MAX ] && { d=capped; break; }
  done
  # the last 30 s: means, and the throttle words seen through the whole load
  awk -F, -v tag="$1" -v d="$d" -v s=$((SECONDS - t0)) '$14==tag { n++; for(k=2;k<=13;k++) v[n,k]=$k; if($2>mx)mx=$2 }
    END { for(i=n-29;i<=n;i++) for(k=2;k<=13;k++) m[k]+=v[i,k]/30
      printf "%-10s %4ds %-7s tctl %.1f (max %.1f) gpu %.0f nvme %.1f dimm %.1f  rapl %.1f W  sclk %d  gpubusy %d vcn %d  cpuMHz %d util %d\n", tag, s, d, m[2], mx, m[3], m[4], m[5], m[7], m[8], m[9], m[10], m[11], m[13] }' /tmp/tlog.csv
  echo "           page: $(journalctl --user -u stresshttp --no-pager -o cat -n 40 | grep -o 'report?[^ ]*' | tail -1)   hud: $(python3 /tmp/cdp.py 'document.getElementById("hud").textContent' 2>/dev/null)"
  echo "           throttle words since start: $(awk -F, -v a="$THR0" 'NR>a {print $2}' /tmp/thr.csv | sort | uniq -c | tr '\n' ' ')"
  THR0=$(wc -l < /tmp/thr.csv)
}
THR0=$(wc -l < /tmp/thr.csv)
CLIP="/clip.mp4"
while read -r tag query; do show "$tag" "$query"; settle "$tag"; done <<LIST
full c=1&res=1920&m=1&mres=768&taps=6&cpu=16&video=$CLIP
memory c=0&m=1&mres=1024&taps=6&cpu=0&video=$CLIP
cooldown c=0&m=0&cpu=0
LIST
echo done
systemctl --user stop "stressscreen*"; echo cool > /tmp/tlog.tag
