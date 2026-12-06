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
  // Held now: a work may replace Function.prototype.call or Set.prototype.has.
  const apply = Reflect.apply;
  const has = Set.prototype.has;
  for (const name of ['WebGLRenderingContext', 'WebGL2RenderingContext']) {
    const proto = globalThis[name] && globalThis[name].prototype;
    if (!proto) continue;
    const real = proto.getParameter;
    const {getParameter} = {
      getParameter(pname) {
        // No argument: the browser's own error.
        if (arguments.length === 0) return apply(real, this, []);
        // The browser converts its argument to a GLenum, so "3379" and a
        // boxed number name the same limit. Convert once, here, and hand the
        // browser the result: an object whose valueOf changes between calls
        // must not be asked twice.
        const name = pname >>> 0;
        const value = apply(real, this, [name]);
        return typeof value === 'number' && value > ceiling && apply(has, limited, [name]) ? ceiling : value;
      },
    };
    Object.defineProperty(proto, 'getParameter',
      {value: getParameter, writable: true, enumerable: true, configurable: true});
  }
})())JS";
}
