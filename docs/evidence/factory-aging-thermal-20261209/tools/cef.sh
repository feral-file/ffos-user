#!/bin/bash
# cef.sh <tag> <query> <seconds>: the stress page in the develop feral-display --cef, as ff1-burnin.sh screen_once runs the factory page.
FD=/home/feralfile/ffd-dev/usr/lib/feral-display/feral-display
echo "$1" > /tmp/tlog.tag
systemctl --user stop "stressscreen*" 2>/dev/null; sleep 3; systemctl --user reset-failed 2>/dev/null; rm -rf /tmp/stress-profile
systemd-run --user --unit="stressscreen-$1-$RANDOM" --collect -E XDG_RUNTIME_DIR=/run/user/1000 -E AMD_DEBUG=nodcc \
  cage -s -- $FD --cef "--ffos-start-url=http://127.0.0.1:8181/index.html?$2" --no-sandbox \
  --autoplay-policy=no-user-gesture-required --ozone-platform=wayland \
  --enable-features=UseOzonePlatform,VaapiVideoDecoder,VaapiIgnoreDriverChecks,Vulkan,DefaultANGLEVulkan,VulkanFromANGLE \
  --user-data-dir=/tmp/stress-profile --remote-debugging-port=9333 >/dev/null 2>&1
sleep "$3"
tail -n 4 /tmp/tlog.csv | cut -d, -f1-13
journalctl --user -u stresshttp --no-pager -o cat -n 30 | grep -o 'report?[^ ]*' | tail -2
python3 /tmp/cdp.py 'JSON.stringify({hud:document.getElementById("hud").textContent,iw:innerWidth,ih:innerHeight,ua:navigator.userAgent,r:(()=>{const g=document.createElement("canvas").getContext("webgl2");const e=g.getExtension("WEBGL_debug_renderer_info");return e?g.getParameter(e.UNMASKED_RENDERER_WEBGL):"?"})()})' 2>&1 | tail -1
