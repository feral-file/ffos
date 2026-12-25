// Cache only view-independent candidate lists. A prediction may warm this
// cache but cannot select the actual draw or suppress a visibility test.
export function makePlans(uv, indices, capacity = 128) {
  const plans = new Map(),
    bins = 128;
  const low = new Float32Array(indices.length / 3),
    high = low.slice();
  for (let j = 0; j < indices.length; j += 3) {
    const a = uv[2 * indices[j] + 1],
      b = uv[2 * indices[j + 1] + 1],
      c = uv[2 * indices[j + 2] + 1];
    low[j / 3] = Math.min(a, b, c);
    high[j / 3] = Math.max(a, b, c);
  }
  function band(power, threshold, divisor, bound, min) {
    if (!(power > 0 && threshold > 0 && divisor > 0 && bound > 0 && min >= 0)) return -1;
    const start = Math.ceil(bins * min ** (1 / power)) + 4;
    const end = Math.min(
      bins,
      Math.floor(bins * (threshold / (1 + bound / divisor)) ** (1 / power)) - 4,
    );
    return start < end ? start * (bins + 1) + end : -1;
  }
  function get(key) {
    if (key === -1) return null;
    if (plans.has(key)) return plans.get(key);
    const a = Math.floor(key / (bins + 1)) / bins,
      b = (key % (bins + 1)) / bins;
    const ranges = [];
    for (let i = 0; i < low.length; i++) {
      if (low[i] < a || high[i] > b) continue;
      if (ranges.at(-1) === i * 3) ranges[ranges.length - 1] += 3;
      else ranges.push(i * 3, i * 3 + 3);
    }
    if (plans.size >= capacity) plans.delete(plans.keys().next().value);
    plans.set(key, ranges);
    return ranges;
  }
  return { band, get, has: (key) => plans.has(key), size: () => plans.size };
}

export function projectedFilter(vertices, indices) {
  const x = new Float64Array(vertices.length / 3),
    y = x.slice(),
    out = indices.slice();
  return function filter(matrix, projection, width, height, ranges) {
    if (!ranges?.length || projection[3] || projection[7] || projection[11] || projection[15] !== 1)
      return indices;
    const m = matrix,
      sx = (projection[0] * width) / 2,
      sy = (projection[5] * height) / 2;
    if (
      projection[1] ||
      projection[2] ||
      projection[4] ||
      projection[6] ||
      projection[8] ||
      projection[9]
    )
      return indices;
    for (let i = 0; i < x.length; i++) {
      const j = i * 3,
        a = vertices[j],
        b = vertices[j + 1],
        c = vertices[j + 2];
      x[i] = (m[0] * a + m[4] * b + m[8] * c) * sx;
      y[i] = (m[1] * a + m[5] * b + m[9] * c) * sy;
    }
    let cursor = 0,
      count = 0;
    for (let k = 0; k < ranges.length; k += 2) {
      const begin = ranges[k],
        end = ranges[k + 1];
      out.set(indices.subarray(cursor, begin), count);
      count += begin - cursor;
      for (let j = begin; j < end; j += 3) {
        const a = indices[j],
          b = indices[j + 1],
          c = indices[j + 2];
        const u = x[b] - x[a],
          v = y[b] - y[a],
          r = x[c] - x[a],
          s = y[c] - y[a];
        const area = u * s - v * r;
        // Admission limits each triangle to 1/32 UV span. Reserve four bins.
        // Retain uncertain silhouettes where MSAA extrapolates outside the triangle.
        if (!(area * area > Math.max(u * u + v * v, r * r + s * s, (r - u) ** 2 + (s - v) ** 2))) {
          out[count++] = a;
          out[count++] = b;
          out[count++] = c;
        }
      }
      cursor = end;
    }
    out.set(indices.subarray(cursor), count);
    return out.subarray(0, count + indices.length - cursor);
  };
}
export function geometry(proto, stats, bound, low) {
  const buffers = new WeakMap(),
    locations = new WeakMap(),
    records = new WeakMap(),
    ctx = new WeakMap();
  function get(g) {
    if (!ctx.has(g))
      ctx.set(g, { attrs: new Map(), meshes: new WeakMap(), bytes: 0, meshCount: 0 });
    return ctx.get(g);
  }
  const { bindBuffer, bufferData, drawElements } = proto;
  const after = (key, fn) => {
    const raw = proto[key];
    if (!raw) return;
    proto[key] = function (...a) {
      const v = raw.apply(this, a);
      fn(get(this), this, v, ...a);
      return v;
    };
  };
  after('bindBuffer', (c, g, _, t, b) => {
    if (t === g.ARRAY_BUFFER) c.array = b;
    else if (t === g.ELEMENT_ARRAY_BUFFER) c.idx = b;
  });
  after('bufferData', (c, g, _, t, a, usage) => {
    const b = t === g.ARRAY_BUFFER ? c.array : c.idx;
    if (!b) return;
    buffers.delete(b);
    if (
      c.bytes < 16777216 &&
      usage === g.STATIC_DRAW &&
      (a instanceof Float32Array || a instanceof Uint16Array) &&
      a.byteLength < 1048576
    ) {
      buffers.set(b, a.slice());
      c.bytes += a.byteLength;
    }
  });
  after('bufferSubData', (c, g, _, t) => buffers.delete(t === g.ARRAY_BUFFER ? c.array : c.idx));
  after('deleteBuffer', (_, g, v, b) => buffers.delete(b));
  after('vertexAttribPointer', (c, g, _, i, n, t, normalized, stride, offset) => {
    c.attrs.set(
      i,
      !normalized && t === g.FLOAT && !stride && !offset ? { buffer: c.array, n } : null,
    );
  });
  after('disableVertexAttribArray', (c, g, _, i) => c.attrs.delete(i));
  after('getExtension', (c, g, extension, name) => {
    if (extension && String(name).toLowerCase() === 'oes_vertex_array_object' && !c.wrapped) {
      c.wrapped = true;
      const bind = extension.bindVertexArrayOES;
      extension.bindVertexArrayOES = function (...args) {
        c.attrs.clear();
        c.idx = null;
        return bind.apply(this, args);
      };
    }
  });
  after('viewport', (c, g, _, x, y, w, h) => {
    c.vp = [x, y, w, h];
  });
  after('useProgram', (c, g, _, p) => (c.p = p));
  after('getUniformLocation', (c, g, l, p, k) => {
    if (l) locations.set(l, { p, k });
  });
  for (const key of ['uniform1f', 'uniform1fv', 'uniformMatrix4fv'])
    after(key, (c, g, _, l, a, b) => {
      const u = locations.get(l),
        r = u && records.get(u.p);
      if (u && c.p !== u.p) return;
      if (!r || !r.keys.includes(u.k)) return;
      if (key === 'uniformMatrix4fv') {
        if (a || b?.length !== 16) {
          records.delete(u.p);
          return;
        }
        r.values[u.k] = new Float32Array(b);
      } else if (key === 'uniform1fv') {
        if (a?.length !== 1) {
          records.delete(u.p);
          return;
        }
        r.values[u.k] = Math.fround(a[0]);
      } else r.values[u.k] = Math.fround(a);
    });
  function link(g, p, fragment) {
    if (!fragment.includes('gl_FragCoord') || !fragment.includes('taylorInvSqrt')) return;
    const vs = g
      .getAttachedShaders(p)
      .map((s) => g.getShaderSource(s))
      .find((s) => s?.includes('gl_Position'));
    if (!vs || /#define\s+(?:main|uv|position|vec4|gl_Position)\b/.test(vs)) return;
    const v =
      /void\s+main\s*\(\s*\)\s*\{\s*(\w+)\s*=\s*(\w+)\s*;\s*gl_Position\s*=\s*(\w+)\s*\*\s*(\w+)\s*\*\s*vec4\((\w+)\.xyz,\s*1\.0\);\s*\}\s*$/.exec(
        vs,
      );
    const f =
      /float\s+(\w+)\s*=\s*pow\(abs\((\w+)\.y\),\s*(\w+)\);\s*float\s+\w+\s*=[^;]+\/\s*(\w+);\s*gl_FragColor\s*=.*>=\s*(\w+)\s*\?/.exec(
        fragment,
      );
    if (!v || !f || v[1] !== f[2]) return;
    const macros = [...vs.matchAll(/^\s*#define\s+(\w+)/gm)].map((m) => m[1]);
    if (macros.some((k) => v.slice(1).includes(k))) return;
    if (![v[3], v[4]].every((n) => new RegExp('\\buniform\\s+mat4\\s+' + n + '\\s*;').test(vs)))
      return;
    if (!new RegExp('\\buniform\\s+float\\s+' + f[3] + '\\s*;').test(fragment)) return;
    records.set(p, {
      keys: [v[3], v[4], f[3], f[4], f[5]],
      values: Object.create(null),
      uv: g.getAttribLocation(p, v[2]),
      pos: g.getAttribLocation(p, v[5]),
    });
    stats.recognized = true;
  }
  function filter(g, args) {
    const c = get(g),
      r = records.get(c.p);
    if (
      c.vp &&
      (c.vp[0] !== 0 ||
        c.vp[1] !== 0 ||
        c.vp[2] !== g.drawingBufferWidth ||
        c.vp[3] !== g.drawingBufferHeight)
    )
      return false;
    if (!r || args[0] !== g.TRIANGLES || args[2] !== g.UNSIGNED_SHORT || args[3] !== 0)
      return false;
    const [proj, m, pow, div, threshold] = r.keys.map((k) => r.values[k]);
    const a = c.attrs.get(r.pos),
      b = c.attrs.get(r.uv);
    const idx = buffers.get(c.idx),
      pos = buffers.get(a?.buffer),
      uv = buffers.get(b?.buffer);
    if (
      !idx ||
      !pos ||
      !uv ||
      a.n !== 3 ||
      b.n !== 2 ||
      idx.length !== args[1] ||
      !proj ||
      !m ||
      !pow ||
      !div ||
      !threshold
    ) {
      return false;
    }
    if (
      !(pow > 0 && pow <= 8 && div >= 0.25 && div <= 65536 && threshold > 0.0001 && threshold <= 1)
    )
      return false;
    if (m[3] || m[7] || m[11] || m[15] !== 1) return false;
    let mesh = c.meshes.get(idx);
    if (!mesh || mesh.pos !== pos || mesh.uv !== uv) {
      if (c.meshCount >= 8) return false;
      if (
        idx.length > 65535 ||
        idx.length % 3 ||
        !(idx instanceof Uint16Array) ||
        !(pos instanceof Float32Array) ||
        !(uv instanceof Float32Array) ||
        pos.length * 2 !== uv.length * 3
      )
        return false;
      for (let i = 0; i < idx.length; i += 3) {
        const v = [0, 1, 2].map((j) => uv[2 * idx[i + j] + 1]);
        if (
          !(Math.min(...v) >= 0 && Math.max(...v) <= 1 && Math.max(...v) - Math.min(...v) <= 1 / 32)
        )
          return false;
      }
      mesh = { pos, uv, plans: makePlans(uv, idx), filter: projectedFilter(pos, idx) };
      c.meshes.set(idx, mesh);
      c.meshCount++;
    }
    const key = mesh.plans.band(pow, threshold - 0.0001, div, bound, low);
    if (mesh.plans.has(key)) stats.reuse = (stats.reuse || 0) + 1;
    const part = mesh.filter(
      m,
      proj,
      g.drawingBufferWidth,
      g.drawingBufferHeight,
      mesh.plans.get(key),
    );
    if (part.length >= idx.length) return false;
    c.scratch ??= g.createBuffer();
    if (!c.scratch) return false;
    bindBuffer.call(g, g.ELEMENT_ARRAY_BUFFER, c.scratch);
    try {
      bufferData.call(g, g.ELEMENT_ARRAY_BUFFER, part, g.STREAM_DRAW);
      drawElements.call(g, g.TRIANGLES, part.length, g.UNSIGNED_SHORT, 0);
      stats.trim = (stats.trim || 0) + (idx.length - part.length) / 3;
    } finally {
      bindBuffer.call(g, g.ELEMENT_ARRAY_BUFFER, c.idx);
    }
    return true;
  }
  return { link, filter, reset: (p) => records.delete(p) };
}
