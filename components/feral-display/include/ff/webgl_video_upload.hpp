#pragma once

namespace ff {
// ANGLE Vulkan cannot import FF1's VA-API NV12 frames into GL directly.
// Stage the observed texImage2D(video) overload through one RGBA surface per
// document. This keeps the first play gesture and the hardware decoder alive.
inline constexpr char webgl_video_upload[] = R"JS((() => {
  const Canvas = globalThis.OffscreenCanvas;
  const Video = globalThis.HTMLVideoElement;
  if (!Canvas || !Video) return;
  const apply = Reflect.apply;
  let scratch;

  function stage(video) {
    const width = video.videoWidth, height = video.videoHeight;
    if (video.readyState < 2 || !width || !height) return video;
    try {
      if (!scratch || scratch.canvas.width !== width || scratch.canvas.height !== height) {
        scratch = new Canvas(width, height).getContext('2d');
        if (!scratch) return video;
        // A transparent frame must replace all pixels from the previous upload.
        scratch.globalCompositeOperation = 'copy';
      }
      if (!scratch.isContextLost()) {
        scratch.drawImage(video, 0, 0);
        return scratch.canvas;
      }
    } catch {
      // Leave validation and the existing software-decode fallback to Chromium and the host.
    }
    scratch = undefined;
    return video;
  }

  for (const context of [globalThis.WebGLRenderingContext, globalThis.WebGL2RenderingContext]) {
    if (!context) continue;
    const real = context.prototype.texImage2D;
    const {texImage2D} = {
      texImage2D(target, level, internal, format, type, source) {
        // TEXTURE_2D, RGBA, UNSIGNED_BYTE. Forward every other overload verbatim.
        if (arguments.length !== 6 || target !== 0x0DE1 || internal !== 0x1908 ||
            format !== 0x1908 || type !== 0x1401 || !(source instanceof Video))
          return apply(real, this, arguments);
        const frame = stage(source);
        try {
          return apply(real, this, [target, level, internal, format, type, frame]);
        } catch (error) {
          // WebGL rejects a cross-origin canvas. Never reuse the tainted surface.
          scratch = undefined;
          throw error;
        }
      },
    };
    context.prototype.texImage2D = texImage2D;
  }
})())JS";
}  // namespace ff
