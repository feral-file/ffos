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
  assert.match(rewrite(noise), /4\.0\/rate/);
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
