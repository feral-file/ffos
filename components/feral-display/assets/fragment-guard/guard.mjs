import { geometry } from './geometry.mjs';
// Experimental bounds for highp simplex noise on FF1. Retain the reference
// path near the singularity. The geometry and fragment decisions must agree.
const SIMPLEX_BOUND = 2.2;
const MIN_INPUT = 0.0009765625;
// Diagnostic WebGL 1 specialization. No page URLs, asset IDs or material names.
export function specialize(source, simplex) {
  if (
    !simplex ||
    typeof source !== 'string' ||
    source.length > 65536 ||
    !source.includes('gl_FragColor') ||
    source.includes('ffSkipBounded')
  )
    return;
  const strip = (s) => s.replace(/\/\*[\s\S]*?\*\/|\/\/[^\n]*/g, (m) => ' '.repeat(m.length));
  const clean = strip(source);
  if (/\\|\b(?:discard|inout|out|dFdx|dFdy|fwidth|gl_FragDepth\w*)\b/.test(clean)) return;
  // Ignore only inert object macros. A preprocessor substitution can invalidate a bound.
  const defs = [];
  const code = clean.replace(
    /^[ \t]*#define[ \t]+([A-Za-z_]\w*)(?:[ \t]+\w+)?[ \t]*$/gm,
    (s, id) => {
      defs.push(id);
      return ' '.repeat(s.length);
    },
  );
  if (
    code.includes('#') ||
    defs.some((id) => new RegExp('\\b' + id + '\\b').test(code)) ||
    !/^\s*precision\s+highp\s+float\s*;/.test(code) ||
    (code.match(/precision\s+\w+\s+float/g) || []).length !== 1
  )
    return;
  const main = /void\s+main\s*\(\s*(?:void)?\s*\)\s*\{([^{}]+)\}\s*$/.exec(code);
  if (!main) return;
  const prefix = code.slice(0, main.index);
  const body = main[1].split(';').map((s) => s.trim());
  if (body.length !== 4 || body[3]) return;
  const base = /^float\s+(\w+)\s*=\s*([^;]+)$/.exec(body[0]);
  const term = /^float\s+(\w+)\s*=\s*(\w+)\s*\(([^;]+)\)\s*\*\s*(\w+)\s*\/\s*(\w+)$/.exec(body[1]);
  const gate =
    /^gl_FragColor\s*=\s*vec4\s*\(([^;?]+),\s*(\w+)\s*[+-]\s*(\w+)\s*>=?\s*(\w+)\s*\?\s*(\w+)\s*:\s*0\.0+\s*\)$/.exec(
      body[2],
    );
  if (!base || !term || !gate) return;
  const [, x] = base,
    [, y, fn, arg, scale, den] = term,
    [, rgb, left, right, threshold, opacity] = gate;
  if (
    scale !== x ||
    left !== x ||
    right !== y ||
    new Set([x, y, den, threshold, opacity]).size !== 5
  )
    return;
  const uniform = (id) =>
    new RegExp('\\buniform\\s+(?:highp\\s+)?float\\s+' + id + '\\s*;').test(prefix);
  if (![den, threshold, opacity].every(uniform)) return;
  // Only permit simple color expressions. No texture reads, implicit derivatives or writes.
  if (
    /[^\w.,() +*\/\s-]|\+\+|--/.test(rgb) ||
    [...rgb.matchAll(/(\w+)\s*\(/g)].some((m) => !['mix', 'vec3'].includes(m[1]))
  )
    return;
  if (/\b(?:mix|sin|cos)\s*\([^;{}]*\)\s*\{/.test(prefix)) return;
  if (!/^(?:vec3|mix)\s*\([^;]+\)$/.test(rgb.trim())) return;
  const compact = (s) => s.replace(/\s+/g, '');
  const a = compact(arg);
  let bound;
  if (['sin', 'cos'].includes(fn) && a === x) bound = '1.01';
  else {
    if (a !== 'gl_FragCoord.xyz/(' + x + '*' + x + ')') return;
    // Compare the library implementation, never trust a function name alone.
    const tokens = (s) =>
      strip(s)
        .trim()
        .replace(/\s+/g, ' ')
        .replace(/\s*([^\w\s])\s*/g, '$1');
    const expected = tokens(simplex).replace(/\bsnoise\b/g, fn);
    if (!tokens(prefix).endsWith(expected)) return;
    bound = String(SIMPLEX_BOUND);
  }
  const at = code.indexOf(';', main.index) + 1;
  // The extra uniform is zero except during a validated draw. Keep the
  // reference calculation near the singularity and at the threshold.
  const early =
    '\nif(' +
    x +
    '*ffSkipBounded>=' +
    MIN_INPUT +
    ' && ' +
    x +
    '<=1.0 && ' +
    den +
    '>=0.25 && ' +
    x +
    '*(1.0+' +
    bound +
    '/' +
    den +
    ')+0.0001<' +
    threshold +
    '){discard;}\n';
  return (
    source.slice(0, main.index) +
    'uniform float ffSkipBounded;\n' +
    source.slice(main.index, at) +
    early +
    source.slice(at)
  );
}

export function eligible(g) {
  const is = (p, v) => g.getParameter(p) === v;
  return (
    is(g.FRAMEBUFFER_BINDING, null) &&
    g.isEnabled(g.BLEND) &&
    !g.isEnabled(g.STENCIL_TEST) &&
    !g.isEnabled(g.SAMPLE_ALPHA_TO_COVERAGE) &&
    is(g.DEPTH_WRITEMASK, false) &&
    is(g.BLEND_SRC_RGB, g.SRC_ALPHA) &&
    is(g.BLEND_DST_RGB, g.ONE_MINUS_SRC_ALPHA) &&
    is(g.BLEND_SRC_ALPHA, g.ONE) &&
    is(g.BLEND_DST_ALPHA, g.ONE_MINUS_SRC_ALPHA) &&
    is(g.BLEND_EQUATION_RGB, g.FUNC_ADD) &&
    is(g.BLEND_EQUATION_ALPHA, g.FUNC_ADD)
  );
}

export function install(simplex, specialize, eligible) {
  if (typeof WebGLRenderingContext === 'undefined') return;
  const proto = WebGLRenderingContext.prototype;
  const shaders = new WeakMap(),
    programs = new WeakMap(),
    contexts = new WeakSet();
  const candidates = new WeakSet();
  const stats = { compiled: 0, enabled: 0, fallback: 0 };
  const { shaderSource, compileShader, linkProgram, getShaderSource } = proto;
  proto.getShaderSource = function (shader) {
    const src = getShaderSource.call(this, shader);
    return src === null ? null : (shaders.get(shader) ?? src);
  };
  proto.shaderSource = function (shader, src) {
    shaders.delete(shader);
    const next = specialize(src, simplex);
    if (next) {
      shaders.set(shader, src);
      candidates.add(this);
    }
    return shaderSource.call(this, shader, next || src);
  };
  proto.compileShader = function (shader) {
    compileShader.call(this, shader);
    if (shaders.has(shader) && !this.getShaderParameter(shader, this.COMPILE_STATUS)) {
      shaderSource.call(this, shader, shaders.get(shader));
      shaders.delete(shader);
      compileShader.call(this, shader);
    }
  };
  proto.linkProgram = function (program) {
    geo.reset(program);
    programs.delete(program);
    linkProgram.call(this, program);
    if (!candidates.has(this)) return;
    const shader = this.getAttachedShaders(program)?.find((s) => shaders.has(s));
    if (!shader) return;
    if (!this.getProgramParameter(program, this.LINK_STATUS)) {
      shaderSource.call(this, shader, shaders.get(shader));
      shaders.delete(shader);
      compileShader.call(this, shader);
      linkProgram.call(this, program);
      return;
    }
    const loc = this.getUniformLocation(program, 'ffSkipBounded');
    if (loc) {
      programs.set(program, loc);
      contexts.add(this);
      stats.compiled++;
      geo.link(this, program, shaders.get(shader));
    }
  };
  // Invalidate even on redundant calls. Never infer that a setter succeeded:
  // query the actual GL state on the next draw. A null location is a miss.
  const geo = geometry(proto, stats, SIMPLEX_BOUND, MIN_INPUT);
  const state = new WeakMap();
  for (const key of [
    'useProgram',
    'enable',
    'disable',
    'blendFunc',
    'blendFuncSeparate',
    'blendEquation',
    'blendEquationSeparate',
    'depthMask',
    'bindFramebuffer',
    'linkProgram',
    'deleteFramebuffer',
  ]) {
    const set = proto[key];
    if (!set) continue;
    proto[key] = function (...args) {
      state.delete(this);
      return set.apply(this, args);
    };
  }
  for (const key of ['drawElements', 'drawArrays']) {
    const draw = proto[key];
    proto[key] = function (...args) {
      if (!contexts.has(this)) return draw.apply(this, args);
      let record = state.get(this);
      if (!record) {
        const loc = programs.get(this.getParameter(this.CURRENT_PROGRAM));
        record = { loc, allowed: loc && eligible(this) };
        state.set(this, record);
      }
      const { loc, allowed } = record;
      if (!loc) return draw.apply(this, args);
      if (!allowed) {
        stats.fallback++;
        return draw.apply(this, args);
      }
      stats.enabled++;
      this.uniform1f(loc, 1);
      try {
        if (key === 'drawElements' && geo.filter(this, args)) return;
        return draw.apply(this, args);
      } finally {
        this.uniform1f(loc, 0);
      }
    };
  }
  return stats;
}
