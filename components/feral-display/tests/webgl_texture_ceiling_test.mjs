// Run with Node 22+ and the WebSocket URL of a disposable Chromium page.
// Reads the limits through a real WebGL context, before and after the script.
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { diagnosticSession } from '../tools/diagnostic-cdp.mjs';

const header = await readFile(new URL('../include/ff/webgl_texture_ceiling.hpp', import.meta.url), 'utf8');
const source = header.match(/R"JS\(([\s\S]+)\)JS"/)[1];
assert.match(source, /const ceiling = 8192;/);
const page = await diagnosticSession(process.argv[2]);
const url = 'data:text/html;base64,' + Buffer.from('<canvas></canvas>').toString('base64');

async function limits() {
  await page.call('Page.navigate', {url});
  const {result, exceptionDetails} = await page.call('Runtime.evaluate', {
    expression: `(async () => {
      if (document.readyState !== 'complete')
        await new Promise(resolve => window.addEventListener('load', resolve, {once: true}));
      const read = kind => {
        const gl = document.createElement('canvas').getContext(kind);
        if (!gl) return null;
        return {texture: gl.getParameter(gl.MAX_TEXTURE_SIZE), renderbuffer: gl.getParameter(gl.MAX_RENDERBUFFER_SIZE),
                cube: gl.getParameter(gl.MAX_CUBE_MAP_TEXTURE_SIZE), viewport: Array.from(gl.getParameter(gl.MAX_VIEWPORT_DIMS)),
                units: gl.getParameter(gl.MAX_TEXTURE_IMAGE_UNITS), version: gl.getParameter(gl.VERSION),
                name: gl.getParameter.name, arity: gl.getParameter.length,
                // Every spelling the browser converts to the same GLenum.
                spellings: [String(gl.MAX_TEXTURE_SIZE), new Number(gl.MAX_TEXTURE_SIZE), gl.MAX_TEXTURE_SIZE + 2 ** 32,
                            {valueOf: () => gl.MAX_TEXTURE_SIZE}].map(pname => gl.getParameter(pname)),
                noArgument: (() => { try { gl.getParameter(); return 'returned'; } catch (error) { return error.name; } })(),
                wrongReceiver: (() => { try { gl.getParameter.call({}, gl.MAX_TEXTURE_SIZE); return 'returned'; } catch (error) { return error.name; } })(),
                // An argument that converts differently each time is converted once.
                once: (() => { let asked = 0; const value = gl.getParameter({valueOf() { if (asked++) throw new Error('asked twice'); return gl.MAX_TEXTURE_SIZE; }}); return value; })(),
                otherFirst: (() => { let asked = 0; return gl.getParameter({valueOf: () => asked++ ? gl.MAX_TEXTURE_SIZE : gl.MAX_TEXTURE_IMAGE_UNITS}); })(),
                // A lost context answers null, and null must stay null.
                lost: (() => { const dead = document.createElement('canvas').getContext(kind); dead.getExtension('WEBGL_lose_context').loseContext(); return dead.getParameter(dead.MAX_TEXTURE_SIZE); })(),
                // The work replaces the builtins the wrapper could have leaned on.
                tampered: (() => { const saved = [Function.prototype.call, Set.prototype.has, Math.min];
                  Function.prototype.call = () => { throw new Error('call'); }; Set.prototype.has = () => false; Math.min = () => -1;
                  try { return gl.getParameter(gl.MAX_TEXTURE_SIZE); } finally { [Function.prototype.call, Set.prototype.has, Math.min] = saved; } })()};
      };
      return {webgl: read('webgl'), webgl2: read('webgl2')};
    })()`,
    awaitPromise: true,
    returnByValue: true,
  });
  assert.equal(exceptionDetails, undefined);
  return result.value;
}

async function withScript(script, check) {
  const {identifier} = await page.call('Page.addScriptToEvaluateOnNewDocument', {source: script});
  try { check(await limits()); } finally { await page.call('Page.removeScriptToEvaluateOnNewDocument', {identifier}); }
}

try {
  // Without Page.enable Chromium accepts the script and never runs it.
  await page.call('Page.enable');
  const real = await limits();
  assert.ok(real.webgl && real.webgl2, 'This Chromium has no WebGL; run with a GPU or SwiftShader');
  const expect = ceiling => seen => {
    for (const kind of ['webgl', 'webgl2']) {
      for (const limit of ['texture', 'renderbuffer', 'cube'])
        assert.equal(seen[kind][limit], Math.min(real[kind][limit], ceiling), `${kind} ${limit}`);
      // Everything the script does not name reads as the GPU reports it.
      for (const spelled of seen[kind].spellings)
        assert.equal(spelled, Math.min(real[kind].texture, ceiling), `${kind} texture by another spelling`);
      assert.equal(seen[kind].once, Math.min(real[kind].texture, ceiling), `${kind} texture by a one-shot object`);
      assert.equal(seen[kind].otherFirst, real[kind].units, `${kind} a query that names another limit first`);
      assert.equal(seen[kind].lost, null, `${kind} on a lost context`);
      assert.equal(seen[kind].tampered, Math.min(real[kind].texture, ceiling), `${kind} texture after the work replaced builtins`);
      for (const untouched of ['viewport', 'units', 'version', 'name', 'arity', 'noArgument', 'wrongReceiver'])
        assert.deepEqual(seen[kind][untouched], real[kind][untouched], `${kind} ${untouched}`);
    }
  };
  await withScript(source, expect(8192));
  // A ceiling below any real GPU's limit proves the clamp on this machine too.
  await withScript(source.replace('const ceiling = 8192;', 'const ceiling = 1024;'), expect(1024));
  assert.deepEqual(await limits(), real);
  console.log(`WebGL limits clamp to the ceiling; this GPU reports ${real.webgl2.texture}.`);
} finally {
  page.close();
}
