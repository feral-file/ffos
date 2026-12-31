import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { specialize, install, eligible } from '../assets/fragment-guard/guard.mjs';

const lib = readFileSync(
  new URL('../assets/fragment-guard/simplex3.glsl', import.meta.url),
  'utf8',
);
const fixture = (f = 'sin(u)', helpers = '') => `
precision highp float;
uniform float rate;
uniform float minimum;
uniform float gain;
varying float distanceFromEdge;
${helpers}
void main() {
  float u = abs(distanceFromEdge);
  float jitter = ${f} * u / rate;
  gl_FragColor = vec4(vec3(u+jitter), u+jitter > minimum ? gain : 0.0);
}`;
const rewrite = (s) => specialize(s, lib);
test('alternative variable names, signs, functions and thresholds', () => {
  for (const f of ['sin(u)', 'cos(u)']) assert.match(rewrite(fixture(f)), /ffSkipBounded/);
  const noise = fixture('clouds(gl_FragCoord.xyz / (u*u))', lib.replace('snoise', 'clouds'));
  assert.match(rewrite(noise), /2\.2\/rate/);
  assert.equal(rewrite(noise.replace('42.0', '410.0')), undefined);
  assert.equal(rewrite(noise.replace('u*u', 'u+u')), undefined);
});
test('reject unrecognized arithmetic, precision, macros and extra operations', () => {
  for (const [a, b] of [
    ['highp', 'mediump'],
    ['sin(u)', 'unknown(u)'],
    ['sin(u)', 'sin(u)+cos(u)'],
    ['minimum ?', 'minimum * 2.0 ?'],
    ['0.0);', '0.01);'],
    ['vec3(u+jitter)', 'vec3(dFdx(u))'],
    ['float jitter', 'discard;float jitter'],
    ['* u /', '* gain /'],
    ['precision', '#define sin evil\nprecision'],
  ])
    assert.equal(rewrite(fixture().replace(a, b)), undefined, b);
});
test('check state each draw and keep other contexts unchanged', () => {
  class GL {
    constructor() {
      for (const k of [
        'FRAMEBUFFER_BINDING',
        'BLEND',
        'STENCIL_TEST',
        'SAMPLE_ALPHA_TO_COVERAGE',
        'DEPTH_WRITEMASK',
        'BLEND_SRC_RGB',
        'BLEND_DST_RGB',
        'BLEND_SRC_ALPHA',
        'BLEND_DST_ALPHA',
        'BLEND_EQUATION_RGB',
        'BLEND_EQUATION_ALPHA',
        'SRC_ALPHA',
        'ONE_MINUS_SRC_ALPHA',
        'ONE',
        'FUNC_ADD',
        'CURRENT_PROGRAM',
        'COMPILE_STATUS',
        'LINK_STATUS',
      ])
        this[k] = k;
      this.state = {
        FRAMEBUFFER_BINDING: null,
        BLEND: true,
        DEPTH_WRITEMASK: false,
        BLEND_SRC_RGB: this.SRC_ALPHA,
        BLEND_SRC_ALPHA: this.ONE,
        BLEND_DST_RGB: this.ONE_MINUS_SRC_ALPHA,
        BLEND_DST_ALPHA: this.ONE_MINUS_SRC_ALPHA,
        BLEND_EQUATION_RGB: this.FUNC_ADD,
        BLEND_EQUATION_ALPHA: this.FUNC_ADD,
        CURRENT_PROGRAM: {},
      };
      this.flag = 0;
      this.reads = 0;
    }
    shaderSource(s, src) {
      this.shader = s;
      s.src = src;
    }
    compileShader() {}
    linkProgram() {}
    getShaderParameter() {
      return !this.fail;
    }
    getProgramParameter() {
      return !this.fail;
    }
    getAttachedShaders() {
      return [this.shader];
    }
    getUniformLocation() {
      return {};
    }
    uniform1f(loc, v) {
      this.flag = v;
    }
    getParameter(k) {
      this.reads++;
      return this.state[k];
    }
    isEnabled(k) {
      return Boolean(this.state[k]);
    }
    getShaderSource(s) {
      return s.src;
    }
    enable() {}
    disable() {}
    depthMask(v) {
      this.state.DEPTH_WRITEMASK = v;
    }
    useProgram(v) {
      this.state.CURRENT_PROGRAM = v;
    }
    drawArrays() {
      return this.flag;
    }
    drawElements() {
      throw Error('draw');
    }
  }
  globalThis.WebGLRenderingContext = GL;
  try {
    install(lib, specialize, eligible);
    const g = new GL(),
      shader = {};
    g.shaderSource(shader, fixture());
    g.compileShader(shader);
    g.linkProgram(g.state.CURRENT_PROGRAM);
    assert.equal(g.getShaderSource(shader), fixture());
    assert.equal(g.drawArrays(), 1);
    const reads = g.reads;
    assert.equal(g.drawArrays(), 1);
    assert.equal(g.reads, reads, 'steady draws must not re-query GL state');
    g.depthMask(true);
    assert.equal(g.drawArrays(), 0);
    g.depthMask(false);
    assert.equal(g.drawArrays(), 1);
    const program = g.state.CURRENT_PROGRAM;
    g.useProgram({});
    assert.equal(g.drawArrays(), 0);
    g.useProgram(program);
    assert.equal(g.drawArrays(), 1);
    assert.throws(() => g.drawElements(), /draw/);
    assert.equal(g.flag, 0);
    for (const k of Object.keys(g.state).concat('STENCIL_TEST', 'SAMPLE_ALPHA_TO_COVERAGE')) {
      const prev = g.state[k];
      g.state[k] = !prev;
      g.enable(k);
      assert.equal(g.drawArrays(), 0, k);
      g.state[k] = prev;
      g.disable(k);
    }
    g.fail = true;
    g.compileShader(shader);
    assert.equal(shader.src, fixture());
    assert.equal(new GL().drawArrays(), 0);
    const other = new GL();
    const candidate = {};
    other.shaderSource(candidate, fixture());
    other.compileShader(candidate);
    other.fail = true;
    other.linkProgram(other.state.CURRENT_PROGRAM);
    assert.equal(candidate.src, fixture());
    assert.equal(other.drawArrays(), 0);
  } finally {
    delete globalThis.WebGLRenderingContext;
  }
});

import { makePlans, projectedFilter, geometry } from '../assets/fragment-guard/geometry.mjs';

test('keep boundary rows, preserve index order and check projection on every draw', () => {
  const idx = new Uint16Array([0, 1, 2, 3, 4, 5, 6, 7, 8]);
  const uv = new Float32Array([0, 0, 0, 0, 0, 0, 0, 0.2, 0, 0.2, 0, 0.2, 0, 1, 0, 1, 0, 1]);
  const pos = new Float32Array([
    0, 0, 0, 1, 0, 0, 0, 1, 0, 0, 0, 0, 1, 0, 0, 0, 1, 0, 0, 0, 0, 1, 0, 0, 0, 1, 0,
  ]);
  const plans = makePlans(uv, idx, 1);
  const key = plans.band(1, 0.7, 4, 2.2, 0.001);
  const ranges = plans.get(key);
  assert.deepEqual(ranges, [3, 6]);
  assert.equal(plans.get(key), ranges);
  assert.equal(plans.get(plans.band(1, 0.7, 0, 2.2, 0.001)), null);
  plans.get(plans.band(1, 0.8, 4, 2.2, 0.001));
  assert.equal(plans.has(key), false);
  const identity = new Float32Array([1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1]);
  const apply = projectedFilter(pos, idx);
  assert.deepEqual([...apply(identity, identity, 128, 128, ranges)], [0, 1, 2, 6, 7, 8]);
  const edge = identity.slice();
  edge[0] = 0.0001;
  assert.deepEqual([...apply(edge, identity, 128, 128, ranges)], [...idx]);
  const perspective = identity.slice();
  perspective[11] = -1;
  assert.equal(apply(identity, perspective, 128, 128, ranges), idx);
});

test('mesh mutation, viewport, and program changes restore the original draw', () => {
  class GL {
    ARRAY_BUFFER = 1;
    ELEMENT_ARRAY_BUFFER = 2;
    TRIANGLES = 3;
    UNSIGNED_SHORT = 4;
    FLOAT = 5;
    STATIC_DRAW = 6;
    STREAM_DRAW = 7;
    drawingBufferWidth = 128;
    drawingBufferHeight = 128;
    bindBuffer(t, b) {
      if (t === 2) this.index = b;
    }
    bufferData() {}
    bufferSubData() {}
    vertexAttribPointer() {}
    useProgram() {}
    uniform1f() {}
    uniformMatrix4fv() {}
    viewport() {}
    createBuffer() {
      return {};
    }
    getUniformLocation() {
      return {};
    }
    getAttachedShaders() {
      return [
        'uniform mat4 clip;uniform mat4 view;void main(){coord = tex;gl_Position = clip * view * vec4(pt.xyz, 1.0);}',
      ];
    }
    getShaderSource(s) {
      return s;
    }
    getAttribLocation(p, k) {
      return k === 'tex' ? 1 : 0;
    }
    drawElements(t, count) {
      this.drawn = count;
    }
  }
  const filter = geometry(GL.prototype, {}, 2.2, 0.001);
  const g = new GL(),
    program = {},
    indices = {},
    tex = {};
  filter.link(
    g,
    program,
    'uniform float exponent; float u = pow(abs(coord.y), exponent);float v=taylorInvSqrt(gl_FragCoord.xyz)/factor;gl_FragColor = vec4(tint,u-v >= cutoff ? opacity:0.0);',
  );
  g.useProgram(program);
  const id = new Float32Array([1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1]);
  for (const n of ['clip', 'view']) g.uniformMatrix4fv(g.getUniformLocation(program, n), false, id);
  for (const [n, value] of [
    ['exponent', 1],
    ['factor', 4],
    ['cutoff', 0.7],
  ])
    g.uniform1f(g.getUniformLocation(program, n), value);
  g.bindBuffer(1, {});
  g.bufferData(1, new Float32Array([0, 0, 0, 1, 0, 0, 0, 1, 0]), 6);
  g.vertexAttribPointer(0, 3, 5, false, 0, 0);
  g.bindBuffer(1, tex);
  g.bufferData(1, new Float32Array([0, 0.2, 0, 0.2, 0, 0.2]), 6);
  g.vertexAttribPointer(1, 2, 5, false, 0, 0);
  g.bindBuffer(2, indices);
  g.bufferData(2, new Uint16Array([0, 1, 2]), 6);
  const draw = () => filter.filter(g, [3, 3, 4, 0]);
  assert.equal(draw(), true);
  assert.equal(g.index, indices);
  assert.equal(g.drawn, 0);
  g.viewport(0, 0, 32, 32);
  assert.equal(draw(), false);
  g.viewport(0, 0, 128, 128);
  assert.equal(draw(), true);
  g.useProgram({});
  assert.equal(draw(), false);
  g.useProgram(program);
  g.bufferSubData(1, 0, new Float32Array([1, 1]));
  assert.equal(draw(), false);
});
