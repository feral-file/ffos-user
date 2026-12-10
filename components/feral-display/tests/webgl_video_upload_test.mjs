// Run with node --test tests/webgl_video_upload_test.mjs.
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {test} from 'node:test';
import {runInNewContext} from 'node:vm';

const header = readFileSync(new URL('../include/ff/webgl_video_upload.hpp', import.meta.url), 'utf8');
const script = header.match(/R"JS\(([\s\S]+)\)JS"/)[1];
const rgba = [0x0DE1, 0, 0x1908, 0x1908, 0x1401];

for (const name of ['WebGLRenderingContext', 'WebGL2RenderingContext']) {
  test(name + ' stages only ready RGBA video uploads and recovers after a tainted frame', () => {
    class Video {
      videoWidth = 1920;
      videoHeight = 1080;
      readyState = 4;
      currentSrc = 'first.mp4';
      seeking = false;
    }
    class Canvas {
      constructor(width, height) {
        this.width = width;
        this.height = height;
      }
      getContext(kind) {
        assert.equal(kind, '2d');
        return {
          canvas: this,
          isContextLost: () => !!this.lost,
          drawImage(video, x, y) {
            assert.equal(this.globalCompositeOperation, 'copy');
            assert.deepEqual([x, y], [0, 0]);
            this.canvas.frame = video;
            this.canvas.draws = (this.canvas.draws || 0) + 1;
            if (video.crossOriginBlocked) this.canvas.tainted = true;
          },
        };
      }
    }
    class GL {
      conversion = 0x9244;
      getParameter(pname) {
        assert.equal(pname, 0x9243);
        return this.conversion;
      }
      texImage2D(...args) {
        assert.equal(this, gl);
        if (args[5]?.tainted) throw new Error('SecurityError');
        return args;
      }
    }
    runInNewContext(script, {[name]: GL, HTMLVideoElement: Video, OffscreenCanvas: Canvas});
    const gl = new GL();
    const video = new Video();
    const upload = () => gl.texImage2D(...rgba, video)[5];
    gl.unpackColorSpace = 'display-p3';
    gl.conversion = 0;
    assert.equal(upload(), video, 'NONE preserves native video color handling');
    gl.conversion = 0x9244;
    const first = upload();
    gl.conversion = 0;
    assert.equal(upload(), video, 'honor pixelStorei changes after staging');
    gl.conversion = 0x9244;
    assert.ok(first instanceof Canvas);
    assert.equal(first.frame, video);
    assert.equal(upload(), first);
    const second = new Video();
    const other = gl.texImage2D(...rgba, second)[5];
    assert.notEqual(other, first);
    assert.equal(other.frame, second);
    video.readyState = 1;
    video.seeking = true;
    assert.equal(upload(), first, 'loop seek must avoid the native NV12 import');
    assert.equal(first.draws, 2, 'hold the last frame while seeking');
    video.currentSrc = 'new.mp4';
    assert.equal(upload(), video, 'never reuse the previous source during a seek');
    video.seeking = false;
    video.readyState = 4;
    const changed = upload();
    assert.notEqual(changed, first);
    video.videoHeight = 1920;
    const resized = upload();
    assert.notEqual(resized, changed);
    assert.equal(resized.height, 1920);
    video.crossOriginBlocked = true;
    assert.throws(upload, /SecurityError/);
    video.crossOriginBlocked = false;
    const clean = upload();
    assert.notEqual(clean, resized);
    clean.lost = true;
    assert.equal(upload(), video);
    assert.ok(upload() instanceof Canvas);
    video.readyState = 1;
    assert.equal(upload(), video);
    video.readyState = 4;
    for (const args of [[...rgba, first], [...rgba, null], [0x0DE1, 0, 0x1907, 0x1907, 0x1401, video],
                        [0x0DE1, 0, 0x1908, 1920, 1920, 0, 0x1908, 0x1401, video]]) {
      assert.deepEqual(gl.texImage2D(...args), args);
    }
  });
}
