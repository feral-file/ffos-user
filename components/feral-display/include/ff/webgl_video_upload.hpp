#pragma once

namespace ff {
// ANGLE Vulkan cannot import FF1's VA-API NV12 frames into GL directly.
// Stage the observed texImage2D(video) overload through one RGBA surface per
// video element. This keeps the first play gesture and the hardware decoder alive.
inline constexpr char webgl_video_upload[] = R"JS((() => {
  const Canvas = globalThis.OffscreenCanvas;
  const Video = globalThis.HTMLVideoElement;
  if (!Canvas || !Video) return;
  const apply = Reflect.apply;
  const surfaces = new WeakMap();

  function stage(video) {
    const width = video.videoWidth, height = video.videoHeight;
    if (!width || !height) return video;
    if (video.readyState < 2 && !video.seeking) return video;
    try {
      let scratch = surfaces.get(video);
      if (!scratch || scratch.canvas.width !== width || scratch.canvas.height !== height ||
          scratch.source !== video.currentSrc) {
        if (video.readyState < 2) return video;
        const canvas = new Canvas(width, height);
        const context = canvas.getContext('2d');
        if (!context) return video;
        // A transparent frame must replace all pixels from the previous upload.
        context.globalCompositeOperation = 'copy';
        scratch = {canvas, context, source: video.currentSrc};
        surfaces.set(video, scratch);
      }
      if (!scratch.context.isContextLost()) {
        // During a loop seek Chromium can still hand GL the old NV12 frame
        // at HAVE_METADATA. Keep this video's last RGBA frame until the next one.
        if (video.readyState >= 2) scratch.context.drawImage(video, 0, 0);
        return scratch.canvas;
      }
    } catch {
      // Leave validation and the existing software-decode fallback to Chromium and the host.
    }
    surfaces.delete(video);
    return video;
  }

  for (const context of [globalThis.WebGLRenderingContext, globalThis.WebGL2RenderingContext]) {
    if (!context) continue;
    const real = context.prototype.texImage2D;
    const getParameter = context.prototype.getParameter;
    const {texImage2D} = {
      texImage2D(target, level, internal, format, type, source) {
        // TEXTURE_2D, RGBA, UNSIGNED_BYTE. Forward every other overload verbatim.
        if (arguments.length !== 6 || target !== 0x0DE1 || internal !== 0x1908 ||
            format !== 0x1908 || type !== 0x1401 || !(source instanceof Video))
          return apply(real, this, arguments);
        // Canvas uploads can convert to display-p3 even when video conversion
        // was explicitly disabled. Only stage BROWSER_DEFAULT_WEBGL.
        if (apply(getParameter, this, [0x9243]) !== 0x9244)
          return apply(real, this, arguments);
        const frame = stage(source);
        try {
          return apply(real, this, [target, level, internal, format, type, frame]);
        } catch (error) {
          // WebGL rejects a cross-origin canvas. Never reuse the tainted surface.
          surfaces.delete(source);
          throw error;
        }
      },
    };
    context.prototype.texImage2D = texImage2D;
  }
})())JS";
}  // namespace ff
