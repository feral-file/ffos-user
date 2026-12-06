#pragma once

namespace ff {
// The FF1's GPU reports a 16384 texture limit and cannot back a square
// texture of that size: one 16384 x 16384 RGBA image is 1 GiB, against
// 512 MiB of dedicated memory. A work that sizes a shadow map or a frame
// buffer from the reported limit runs ANGLE out of device memory, loses its
// WebGL context and takes the GPU process down with it. Report 8192, a limit
// the device can allocate and one the web already hands works on other
// hardware. Runs in the page's main world before any script of the work.
// Contexts created inside a worker are not covered.
inline constexpr char webgl_texture_ceiling[] = R"JS((() => {
  const ceiling = 8192;
  // MAX_TEXTURE_SIZE, MAX_RENDERBUFFER_SIZE, MAX_CUBE_MAP_TEXTURE_SIZE
  const limited = new Set([0x0D33, 0x84E8, 0x851C]);
  for (const name of ['WebGLRenderingContext', 'WebGL2RenderingContext']) {
    const proto = globalThis[name] && globalThis[name].prototype;
    if (!proto) continue;
    const real = proto.getParameter;
    const {getParameter} = {
      getParameter(pname) {
        const value = real.call(this, pname);
        return limited.has(pname) && typeof value === 'number' ? Math.min(value, ceiling) : value;
      },
    };
    Object.defineProperty(proto, 'getParameter',
      {value: getParameter, writable: true, enumerable: true, configurable: true});
  }
})())JS";
}
