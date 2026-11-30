/* windowbench 可视化页面逻辑：零依赖原生 JS + SVG */
'use strict';

const $ = (id) => document.getElementById(id);
const tooltip = $('tooltip');
const fmt = (x, d = 2) => (x == null ? '—' : Number(x).toLocaleString('zh-CN', { maximumFractionDigits: d }));
const fmtInt = (x) => (x == null ? '—' : Math.round(x).toLocaleString('zh-CN'));
const COLORS = { naive: '#ff6b6b', inc: '#5ab0ff', spill: '#ffb454', heap: '#b78cff', state: '#46d39a', spillBytes: '#ffe08a' };

async function loadJSON(name) {
  const r = await fetch('/api/' + name);
  if (!r.ok) throw new Error((await r.text()) || r.statusText);
  return r.json();
}

function showTip(evt, html) {
  tooltip.innerHTML = html;
  tooltip.style.display = 'block';
  tooltip.style.left = (evt.clientX + 14) + 'px';
  tooltip.style.top = (evt.clientY + 14) + 'px';
}
function hideTip() { tooltip.style.display = 'none'; }

/* ---------- Tab 切换 ---------- */
$('nav').addEventListener('click', (e) => {
  const btn = e.target.closest('button[data-tab]');
  if (!btn) return;
  document.querySelectorAll('nav button').forEach((b) => b.classList.toggle('active', b === btn));
  document.querySelectorAll('.tab').forEach((t) => t.classList.toggle('active', t.id === 'tab-' + btn.dataset.tab));
});

/* ---------- 通用 SVG 折线/柱状图 ---------- */
function svgEl(tag, attrs) {
  const el = document.createElementNS('http://www.w3.org/2000/svg', tag);
  for (const k in attrs) el.setAttribute(k, attrs[k]);
  return el;
}

/*
 * 多系列对数/线性折线图。
 * cfg: { width, height, xLabels, series: [{name,color,data:[number|null], dashed}], yLog }
 */
function lineChart(cfg) {
  const W = cfg.width || 900, H = cfg.height || 300;
  const M = { l: 64, r: 24, t: 18, b: 46 };
  const iw = W - M.l - M.r, ih = H - M.t - M.b;
  const svg = svgEl('svg', { viewBox: `0 0 ${W} ${H}`, width: '100%', height: H });
  const xs = cfg.xLabels.length;
  const allVals = cfg.series.flatMap((s) => s.data).filter((v) => v != null && v > 0);
  if (!allVals.length) return svg;
  let minV = Math.min(...allVals), maxV = Math.max(...allVals);
  const yLog = !!cfg.yLog;
  if (yLog) { minV = Math.min(minV, 0.5); maxV *= 1.15; }
  else { minV = 0; maxV *= 1.08; }
  const xAt = (i) => M.l + (xs <= 1 ? iw / 2 : (i * iw) / (xs - 1));
  const yAt = (v) => {
    if (yLog) return M.t + ih - ((Math.log(v) - Math.log(minV)) / (Math.log(maxV) - Math.log(minV))) * ih;
    return M.t + ih - ((v - minV) / (maxV - minV)) * ih;
  };

  // 网格 + Y 轴刻度
  const ticks = yLog ? logTicks(minV, maxV) : linTicks(minV, maxV, 5);
  for (const tv of ticks) {
    if (tv < minV || tv > maxV) continue;
    const y = yAt(tv);
    svg.appendChild(svgEl('line', { x1: M.l, x2: W - M.r, y1: y, y2: y, stroke: '#2c3a58', 'stroke-dasharray': '3 4' }));
    const t = svgEl('text', { x: M.l - 8, y: y + 4, 'text-anchor': 'end', fill: '#8fa0bd', 'font-size': 11 });
    t.textContent = cfg.tickFmt ? cfg.tickFmt(tv) : fmt(tv);
    svg.appendChild(t);
  }
  // X 轴标签
  cfg.xLabels.forEach((lab, i) => {
    const t = svgEl('text', { x: xAt(i), y: H - M.b + 18, 'text-anchor': 'middle', fill: '#8fa0bd', 'font-size': 11 });
    t.textContent = lab;
    svg.appendChild(t);
  });
  svg.appendChild(svgEl('line', { x1: M.l, x2: M.l, y1: M.t, y2: M.t + ih, stroke: '#2c3a58' }));
  svg.appendChild(svgEl('line', { x1: M.l, x2: W - M.r, y1: M.t + ih, y2: M.t + ih, stroke: '#2c3a58' }));

  cfg.series.forEach((s) => {
    const pts = s.data.map((v, i) => (v == null || v <= 0 ? null : [xAt(i), yAt(v), v, i])).filter(Boolean);
    if (!pts.length) return;
    const path = pts.map((p, i) => (i ? 'L' : 'M') + p[0].toFixed(1) + ' ' + p[1].toFixed(1)).join(' ');
    svg.appendChild(svgEl('path', {
      d: path, fill: 'none', stroke: s.color, 'stroke-width': 2.2,
      'stroke-dasharray': s.dashed ? '6 4' : '',
    }));
    pts.forEach((p) => {
      const c = svgEl('circle', { cx: p[0], cy: p[1], r: 3.4, fill: s.color, style: 'cursor:pointer' });
      c.addEventListener('mousemove', (e) => showTip(e,
        `<b style="color:${s.color}">${s.name}</b><br>${cfg.xLabels[p[3]]}: <b>${cfg.pointFmt ? cfg.pointFmt(p[2]) : fmt(p[2])}</b>`));
      c.addEventListener('mouseleave', hideTip);
      svg.appendChild(c);
    });
  });
  return svg;
}

function logTicks(min, max) {
  const out = [];
  for (let p = Math.floor(Math.log10(min)); p <= Math.ceil(Math.log10(max)); p++) {
    const base = Math.pow(10, p);
    for (const m of [1, 2, 5]) { const v = base * m; if (v >= min && v <= max) out.push(v); }
  }
  return out;
}
function linTicks(min, max, n) {
  const out = [];
  for (let i = 0; i <= n; i++) out.push(min + ((max - min) * i) / n);
  return out;
}

function legendHTML(items) {
  return '<div class="legend">' + items.map(([cls, name]) => `<span class="${cls}">${name}</span>`).join('') + '</div>';
}

/* ---------- ① 动画 ---------- */
let traces = [], curTrace = 0, frameIdx = 0, playTimer = null;

function initAnimation() {
  const sel = $('traceSelect');
  traces.forEach((tr, i) => {
    const o = document.createElement('option');
    o.value = i; o.textContent = tr.name;
    sel.appendChild(o);
  });
  sel.addEventListener('change', () => { curTrace = +sel.value; frameIdx = 0; stopPlay(); renderFrame(); });
  $('playBtn').addEventListener('click', togglePlay);
  $('stepPrev').addEventListener('click', () => { stopPlay(); frameIdx = (frameIdx - 1 + traces[curTrace].frames.length) % traces[curTrace].frames.length; renderFrame(); });
  $('stepNext').addEventListener('click', () => { stopPlay(); frameIdx = (frameIdx + 1) % traces[curTrace].frames.length; renderFrame(); });
  renderFrame();
}

function togglePlay() {
  if (playTimer) { stopPlay(); return; }
  $('playBtn').textContent = '⏸ 暂停';
  playTimer = setInterval(() => {
    const tr = traces[curTrace];
    frameIdx++;
    if (frameIdx >= tr.frames.length) { stopPlay(); frameIdx = tr.frames.length - 1; }
    renderFrame();
  }, 1600 - +$('speed').value);
}
function stopPlay() {
  if (playTimer) clearInterval(playTimer);
  playTimer = null;
  $('playBtn').textContent = '▶ 播放';
}

function renderFrame() {
  const tr = traces[curTrace], f = tr.frames[frameIdx];
  $('traceFrameDesc').innerHTML = `<b>${tr.mode}</b> · ${tr.frameDesc}`;
  $('traceNote').textContent = tr.nullNote;
  $('posLabel').textContent = `${frameIdx + 1} / ${tr.frames.length}，帧区间 [${f.lo}, ${f.hi})`;

  const track = $('rowTrack');
  track.innerHTML = '';
  tr.rows.forEach((r, i) => {
    const cell = document.createElement('div');
    cell.className = 'cell';
    if (r.orderKey == null || r.value == null) cell.classList.add('null');
    if (i >= f.lo && i < f.hi) cell.classList.add('inframe');
    if (i >= f.peerGroup[0] && i < f.peerGroup[1]) cell.classList.add('peer');
    if (i === f.rowIndex) cell.classList.add('current');
    const keyTxt = r.orderKey == null ? 'NULL' : r.orderKey;
    const valTxt = r.value == null ? 'NULL' : r.value;
    cell.innerHTML = `<span class="k">#${i} 键 ${keyTxt}</span><br><span class="v">${valTxt}</span><span class="tag">商户 ${r.distinctKey}</span>`;
    track.appendChild(cell);
  });

  const grid = $('aggGrid');
  grid.innerHTML = '';
  tr.kinds.forEach((name, j) => {
    const v = f.vals[j];
    const d = document.createElement('div');
    d.className = 'agg';
    d.innerHTML = `<div class="name">${name}</div><div class="val">${v == null ? 'NULL' : fmt(v, 2)}</div>`;
    grid.appendChild(d);
  });
}

/* ---------- ② 正确性 ---------- */
function renderCorrectness(containerId, rep, title) {
  const card = $(containerId);
  const ok = rep.failed === 0;
  card.innerHTML = `
    <h2>${title}</h2>
    <div class="statrow" style="margin:10px 0">
      <div class="stat"><b>${rep.cases}</b><span class="muted">帧定义 × 8 聚合 × 3 引擎</span></div>
      <div class="stat"><b style="color:var(--green)">${rep.passed}</b><span class="muted">逐行一致</span></div>
      <div class="stat"><b style="color:${ok ? 'var(--green)' : 'var(--red)'}">${rep.failed}</b><span class="muted">不一致</span></div>
      <div class="stat"><b>${fmtInt(rep.durationMs)} ms</b><span class="muted">含平方级参考实现</span></div>
    </div>
    <div><span class="pill ${ok ? 'ok' : 'bad'}">${ok ? '全部通过：增量 / 落盘结果与参考实现逐行一致' : '存在失败'}</span></div>
    ${rep.firstFailure ? `<div class="errbox" style="margin-top:10px">${rep.firstFailure}</div>` : ''}
    <div class="muted" style="margin-top:10px">
      校验矩阵：17 种帧（ROWS/RANGE × 有界/无界/对等组/空帧/窗口大于分区）× 8 个聚合（SUM/COUNT/COUNT(*)/AVG/MIN/MAX/MEDIAN/COUNT DISTINCT）
      × ASC/DESC × NULLS FIRST/LAST × 参考/增量/落盘三套引擎。浮点聚合按相对容差 1e-9 比较，计数类要求精确相等。
    </div>`;
}

/* ---------- ③ 耗时曲线 ---------- */
function renderTiming(bench) {
  const host = $('timingCharts');
  host.innerHTML = '';
  bench.series.forEach((s) => {
    const wrap = document.createElement('div');
    wrap.className = 'card';
    wrap.style.background = 'var(--panel2)';
    const hasNaive = s.points.some((p) => p.naiveMs > 0);
    const hasSpill = s.points.some((p) => p.spillMs > 0);
    const legend = [['l-inc', '增量 + 线段树']];
    if (hasNaive) legend.unshift(['l-naive', '逐行重算参考']);
    if (hasSpill) legend.push(['l-spill', '落盘外部执行']);
    wrap.innerHTML = `<h3>${s.name}</h3><div class="muted">横轴：${s.xAxis}</div>` + legendHTML(legend);
    const series = [{ name: '增量', color: COLORS.inc, data: s.points.map((p) => p.incrementMs) }];
    if (hasNaive) series.unshift({ name: '参考实现', color: COLORS.naive, data: s.points.map((p) => p.naiveMs) });
    if (hasSpill) series.push({ name: '落盘', color: COLORS.spill, data: s.points.map((p) => p.spillMs), dashed: true });
    wrap.appendChild(lineChart({
      xLabels: s.points.map((p) => p.label),
      series, yLog: true,
      pointFmt: (v) => fmt(v, 3) + ' ms',
    }));
    // 数据表 + 加速比
    const rows = s.points.map((p) => `<tr>
      <td>${p.label}</td><td>${p.naiveMs ? fmt(p.naiveMs, 3) : '—'}</td>
      <td>${fmt(p.incrementMs, 3)}</td><td>${p.spillMs ? fmt(p.spillMs, 3) : '—'}</td>
      <td>${p.speedup ? fmt(p.speedup, 1) + ' ×' : '—'}</td></tr>`).join('');
    wrap.insertAdjacentHTML('beforeend', `<table><thead><tr>
      <th>${s.xAxis}</th><th>参考 ms</th><th>增量 ms</th><th>落盘 ms</th><th>加速比</th>
      </tr></thead><tbody>${rows}</tbody></table>`);
    host.appendChild(wrap);
  });
}

/* ---------- ④ 内存 ---------- */
function humanBytes(n) {
  if (n == null) return '—';
  const u = ['B', 'KB', 'MB', 'GB']; let i = 0;
  while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
  return fmt(n, n < 10 ? 2 : 1) + ' ' + u[i];
}

function renderMemory(bench) {
  const host = $('memoryCharts');
  host.innerHTML = '';
  // 分区大小扫描：堆峰值 + 状态估算 + 树节点
  const part = bench.series.find((s) => s.name.includes('分区大小'));
  if (part) {
    const wrap = document.createElement('div');
    wrap.className = 'card';
    wrap.style.background = 'var(--panel2)';
    wrap.innerHTML = `<h3>分区大小 → 增量算子内存</h3>` +
      legendHTML([['l-heap', 'Go 堆增量峰值 (HeapAlloc)'], ['l-state', '算子状态估算（树+频次表）']]);
    wrap.appendChild(lineChart({
      xLabels: part.points.map((p) => p.label),
      series: [
        { name: '堆峰值', color: COLORS.heap, data: part.points.map((p) => p.heapAllocPeak) },
        { name: '状态估算', color: COLORS.state, data: part.points.map((p) => p.stateBytes) },
      ],
      yLog: true, pointFmt: humanBytes, tickFmt: humanBytes,
    }));
    wrap.insertAdjacentHTML('beforeend', `<table><thead><tr><th>分区行数</th><th>树节点数</th><th>状态估算</th><th>堆峰值</th></tr></thead>
      <tbody>${part.points.map((p) => `<tr><td>${fmtInt(p.size)}</td><td>${fmtInt(p.treeNodes)}</td>
      <td>${humanBytes(p.stateBytes)}</td><td>${humanBytes(p.heapAllocPeak)}</td></tr>`).join('')}</tbody></table>`);
    host.appendChild(wrap);
  }
  // 预算扫描
  const spill = bench.series.find((s) => s.name.includes('内存预算'));
  if (spill) {
    const wrap = document.createElement('div');
    wrap.className = 'card';
    wrap.style.background = 'var(--panel2)';
    wrap.innerHTML = `<h3>内存预算 → 落盘行为（20 万行单分区）</h3>` +
      legendHTML([['l-heap', '堆峰值'], ['l-spillbytes', '临时落盘字节'], ['l-spill', '落盘执行耗时 ms']]);
    wrap.appendChild(lineChart({
      xLabels: spill.points.map((p) => p.label),
      series: [
        { name: '堆峰值', color: COLORS.heap, data: spill.points.map((p) => p.heapAllocPeak) },
        { name: '落盘字节', color: COLORS.spillBytes, data: spill.points.map((p) => p.spillBytes) },
        { name: '耗时 ms', color: COLORS.spill, data: spill.points.map((p) => p.incrementMs), dashed: true },
      ],
      yLog: true, pointFmt: (v) => humanBytes(v) + ' / ' + fmt(v, 2),
    }));
    host.appendChild(wrap);
    $('spillTable').innerHTML = `<h3>落盘路径明细</h3><table><thead><tr>
      <th>预算</th><th>落盘分区数</th><th>块临时文件</th><th>驻留状态上界</th><th>耗时 ms</th></tr></thead><tbody>
      ${spill.points.map((p) => `<tr><td>${p.label}</td><td>${fmtInt(p.spilledParts || 0)}</td>
      <td>${humanBytes(p.spillBytes || 0)}</td><td>${humanBytes(p.stateBytes)}</td><td>${fmt(p.incrementMs, 2)}</td></tr>`).join('')}
      </tbody></table>
      <div class="note">预算高于分区状态需求时分区走纯内存路径（落盘字节为 0）；低于阈值时自动切块落盘，
      驻留的算子状态被钉在预算上界（堆峰值仍包含输入数据切片，属进程总占用），代价是帧计算读取 LRU 缓存中的块。
      COUNT DISTINCT 的精确性前提是帧内不同商户数 ≤ 频次表容量。</div>`;
  }
}

/* ---------- 启动 ---------- */
(async function main() {
  try {
    traces = await loadJSON('traces');
    initAnimation();
  } catch (e) {
    $('rowTrack').innerHTML = `<div class="errbox">动画数据加载失败：${e.message}<br>请先运行 <code>windowbench all</code> 生成数据。</div>`;
  }
  try {
    const c1 = await loadJSON('correctness');
    renderCorrectness('correctnessCard', c1, '全矩阵差分校验（含超大分区裁剪样本）');
    const c2 = await loadJSON('correctness_edge');
    renderCorrectness('correctnessEdgeCard', c2, '边界数据 · 强制全部走块落盘');
  } catch (e) {
    document.querySelectorAll('#tab-correctness .card').forEach((c) => {
      c.innerHTML = `<div class="errbox">校验数据加载失败：${e.message}</div>`;
    });
  }
  try {
    const bench = await loadJSON('benchmark');
    renderTiming(bench);
    renderMemory(bench);
  } catch (e) {
    $('timingCharts').innerHTML = `<div class="errbox">基准数据加载失败：${e.message}</div>`;
    $('memoryCharts').innerHTML = '';
  }
})();
