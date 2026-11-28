(() => {
  'use strict';

  const CFG = JSON.parse(document.getElementById('config').textContent || '{}');
  const $ = (id) => document.getElementById(id);
  const root = document.documentElement;
  const clamp = (v, lo, hi) => Math.max(lo, Math.min(hi, v));
  const rand = (lo, hi) => lo + Math.random() * (hi - lo);
  const nf = new Intl.NumberFormat('en-US');
  const fmtInt = (n) => nf.format(Math.round(n || 0));
  const host = (() => { try { return new URL(CFG.hit).host; } catch (e) { return CFG.hit || ''; } })();

  function fmtMs(ms) {
    if (!ms) return '0 ms';
    if (ms < 1) return ms.toFixed(2) + ' ms';
    if (ms < 100) return ms.toFixed(1) + ' ms';
    if (ms < 10000) return Math.round(ms) + ' ms';
    return (ms / 1000).toFixed(1) + ' s';
  }
  const fmtNs = (ns) => fmtMs((ns || 0) / 1e6);
  function fmtBytes(n) {
    n = Math.max(0, Number(n) || 0);
    if (n < 1024) return Math.round(n) + ' B';
    const units = ['KiB', 'MiB', 'GiB', 'TiB'];
    let u = -1;
    do { n /= 1024; u++; } while (n >= 1024 && u < units.length - 1);
    return (n < 10 ? n.toFixed(1) : Math.round(n)) + ' ' + units[u];
  }
  function fmtClock(sec) {
    sec = Math.max(0, Math.round(sec || 0));
    const h = Math.floor(sec / 3600), m = Math.floor((sec % 3600) / 60), s = sec % 60;
    if (h) return h + 'h ' + m + 'm';
    if (m) return m + 'm ' + String(s).padStart(2, '0') + 's';
    return s + 's';
  }
  function statusClass(s) {
    if (s >= 200 && s < 300) return 's2';
    if (s >= 300 && s < 400) return 's3';
    if (s >= 400 && s < 500) return 's4';
    if (s >= 500) return 's5';
    return 's0';
  }
  function methodClass(m) {
    const up = String(m || 'GET').toUpperCase();
    if (up === 'GET') return 'm-get';
    if (up === 'POST') return 'm-post';
    if (up === 'PUT' || up === 'PATCH') return 'm-put';
    if (up === 'DELETE') return 'm-delete';
    return 'm-other';
  }
  function el(tag, cls, text) {
    const e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text !== undefined && text !== null) e.textContent = text;
    return e;
  }
  function setText(id, text) {
    const e = $(id);
    if (e && e.textContent !== text) e.textContent = text;
  }
  function store(key, value) { try { localStorage.setItem(key, value); } catch (e) {} }

  const state = {
    phase: 'connecting', serverT: 0, tAt: performance.now(), stats: null, finaleShown: false,
    lastFeedSeq: 0, rates: [],
  };
  const serverNow = () => state.serverT + (performance.now() - state.tAt) / 1000;

  // ── palette, theme, effects ──────────────────────────────────────────────
  const P = {};
  function readPalette() {
    const cs = getComputedStyle(root);
    ['bg', 'panel', 'panel-2', 'line', 'line-strong', 'text', 'muted', 'faint', 'pink', 'magenta', 'cyan',
      'yellow', 'orange', 'green', 'red', 'purple', 'sky-top', 'sky-mid', 'sky-low', 'horizon', 'sun-top',
      'sun-mid', 'sun-low', 'mountain', 'grid', 'floor', 'hair', 'robe', 'skin', 'shoe']
      .forEach((k) => { P[k] = cs.getPropertyValue('--' + k).trim(); });
    P.stars = parseFloat(cs.getPropertyValue('--stars')) || 0;
    P.dark = root.dataset.theme !== 'light';
  }
  const fxOn = () => root.dataset.fx !== 'off';
  function syncToggles() { $('fx-toggle').setAttribute('aria-pressed', String(fxOn())); }
  function toggleTheme() {
    const next = root.dataset.theme === 'light' ? 'dark' : 'light';
    root.dataset.theme = next;
    store('lemmings-theme', next);
    readPalette();
    scene.paintBackground();
    charts.redraw();
    capacityUI.drawChart();
  }
  function toggleFx() {
    root.dataset.fx = fxOn() ? 'off' : 'on';
    store('lemmings-fx', root.dataset.fx);
    syncToggles();
  }
  $('theme-toggle').addEventListener('click', toggleTheme);
  $('fx-toggle').addEventListener('click', toggleFx);

  // ── the terrain scene ────────────────────────────────────────────────────
  const SPRITE = {
    top: ['..HHH...', '.HHHHH..', '..SSSH..', '..SS....', '..BBB...', '.SBBBS..', '..BBB...', '..BBB...'],
    legs: [['..L.L...', '.LL.LL..'], ['.L...L..', 'LL...LL.'], ['..L.L...', '..L.L...']],
  };

  class Sprite {
    constructor(scene, slot, id, name, terrain, fromHatch) {
      this.slot = slot; this.id = id; this.name = name || ''; this.terrain = terrain || 0;
      this.lane = rand(scene.laneTop, scene.laneBottom);
      this.dir = Math.random() < 0.5 ? -1 : 1;
      this.speed = rand(24, 42);
      this.walked = rand(0, 20);
      this.hop = 0; this.vh = 0; this.daze = 0; this.glitch = 0; this.stumble = 0;
      this.flash = 0; this.flashColor = ''; this.alpha = 1; this.shrink = 1;
      this.queuePos = 0; this.flawless = false;
      if (fromHatch) {
        this.x = scene.hatchX + rand(-8, 8); this.y = scene.hatchY; this.vy = 0; this.mode = 'fall';
      } else {
        this.x = rand(scene.xMin, scene.xMax); this.y = this.lane; this.mode = 'walk';
      }
    }
  }

  const scene = {
    canvas: $('scene'), ctx: null, W: 0, H: 0, dpr: 1, unit: 1,
    bg: null, slots: new Map(), leaving: [], particles: [], floaters: [],
    hatchOpen: 0, gateGlow: 0, gateFlash: 0, exitGlow: 0, gridPhase: 0, hover: null, followed: null,

    init() {
      this.ctx = this.canvas.getContext('2d');
      new ResizeObserver(() => this.resize()).observe(this.canvas);
      this.canvas.addEventListener('pointermove', (e) => this.onPointer(e, false));
      this.canvas.addEventListener('pointerleave', () => { this.hover = null; this.canvas.style.cursor = 'crosshair'; });
      this.canvas.addEventListener('click', (e) => this.onPointer(e, true));
      this.resize();
    },

    resize() {
      const r = this.canvas.getBoundingClientRect();
      if (!r.width || !r.height) return;
      this.dpr = Math.min(window.devicePixelRatio || 1, 2);
      this.W = r.width; this.H = r.height;
      this.canvas.width = Math.round(r.width * this.dpr);
      this.canvas.height = Math.round(r.height * this.dpr);
      this.unit = clamp(this.W / 900, 0.7, 1.35);
      this.horizon = this.H * 0.5;
      this.laneTop = this.horizon + (this.H - this.horizon) * 0.3;
      this.laneBottom = this.H - 14 * this.unit;
      this.xMin = this.W * 0.14; this.xMax = this.W * 0.84;
      this.hatchX = this.W * 0.09; this.hatchY = this.horizon + 8 * this.unit;
      this.exitX = this.W * 0.925; this.exitY = this.laneTop + (this.laneBottom - this.laneTop) * 0.55;
      this.gateX = this.W * 0.6; this.queueY = this.laneTop + (this.laneBottom - this.laneTop) * 0.4;
      for (const s of this.all()) {
        s.x = clamp(s.x, 0, this.W);
        s.lane = clamp(s.lane, this.laneTop, this.laneBottom);
        if (s.mode === 'walk') s.y = s.lane;
      }
      this.paintBackground();
    },

    *all() { yield* this.slots.values(); yield* this.leaving; },
    depth(y) { return 0.62 + 0.62 * clamp((y - this.laneTop) / (this.laneBottom - this.laneTop), 0, 1); },

    paintBackground() {
      if (!this.W) return;
      const W = this.W, H = this.H, hz = this.horizon, d = this.dpr;
      const bg = document.createElement('canvas');
      bg.width = Math.round(W * d); bg.height = Math.round(H * d);
      const c = bg.getContext('2d');
      c.scale(d, d);

      const sky = c.createLinearGradient(0, 0, 0, hz);
      sky.addColorStop(0, P['sky-top']); sky.addColorStop(0.6, P['sky-mid']); sky.addColorStop(1, P['sky-low']);
      c.fillStyle = sky; c.fillRect(0, 0, W, hz + 1);

      if (P.stars) {
        let seed = 7;
        const rnd = () => ((seed = (seed * 16807) % 2147483647) / 2147483647);
        for (let i = 0; i < 110; i++) {
          c.globalAlpha = 0.25 + rnd() * 0.6;
          c.fillStyle = '#fff';
          c.fillRect(rnd() * W, rnd() * hz * 0.8, rnd() < 0.15 ? 2 : 1, 1);
        }
        c.globalAlpha = 1;
      }

      const R = Math.min(H * 0.3, W * 0.17), cx = W * 0.5, cy = hz - R * 0.28;
      const sun = document.createElement('canvas');
      sun.width = Math.ceil(R * 2 * d); sun.height = Math.ceil(R * 2 * d);
      const sc = sun.getContext('2d');
      sc.scale(d, d);
      const sg = sc.createLinearGradient(0, 0, 0, R * 2);
      sg.addColorStop(0, P['sun-top']); sg.addColorStop(0.5, P['sun-mid']); sg.addColorStop(1, P['sun-low']);
      sc.fillStyle = sg; sc.beginPath(); sc.arc(R, R, R, 0, Math.PI * 2); sc.fill();
      sc.globalCompositeOperation = 'destination-out';
      for (let i = 0; i < 7; i++) {
        const y = R * (1.02 + i * 0.14), h = 1.5 + i * 1.6;
        sc.fillRect(0, y, R * 2, h);
      }
      if (P.dark) { c.shadowColor = P.magenta; c.shadowBlur = 40; }
      c.drawImage(sun, cx - R, cy - R, R * 2, R * 2);
      c.shadowBlur = 0;

      let seed2 = 42;
      const rnd2 = () => ((seed2 = (seed2 * 48271) % 2147483647) / 2147483647);
      [[0.22, 0.55], [0.14, 0.9]].forEach(([height, alpha], layer) => {
        const pts = [[0, hz]];
        for (let x = 0; x <= W + 40; x += 34 + rnd2() * 40) {
          const center = Math.abs(x - cx) / (W * 0.5);
          const h = (layer ? 0.4 : 1) * H * height * (0.25 + 0.75 * rnd2()) * clamp(center * 1.4, 0.15, 1);
          pts.push([x, hz - h]);
        }
        pts.push([W, hz]);
        c.beginPath(); pts.forEach(([x, y], i) => (i ? c.lineTo(x, y) : c.moveTo(x, y))); c.closePath();
        c.fillStyle = P.floor; c.globalAlpha = 0.92; c.fill(); c.globalAlpha = 1;
        c.strokeStyle = P.mountain; c.lineWidth = 1; c.globalAlpha = alpha * (P.dark ? 0.8 : 0.5);
        if (P.dark) { c.shadowColor = P.mountain; c.shadowBlur = 8; }
        c.stroke(); c.shadowBlur = 0; c.globalAlpha = 1;
      });

      const floor = c.createLinearGradient(0, hz, 0, H);
      floor.addColorStop(0, P.floor); floor.addColorStop(1, P.dark ? '#0b0812' : P['panel-2']);
      c.fillStyle = floor; c.fillRect(0, hz, W, H - hz);

      const glow = c.createLinearGradient(0, hz - 2, 0, hz + 6);
      glow.addColorStop(0, 'transparent'); glow.addColorStop(0.5, P.horizon); glow.addColorStop(1, 'transparent');
      c.fillStyle = glow; c.fillRect(0, hz - 2, W, 8);
      this.bg = bg;
    },

    apply(ev) {
      const s = this.slots.get(ev.s);
      switch (ev.k) {
        case 'b': {
          if (s) this.retire(s, 'exit');
          const ns = new Sprite(this, ev.s, ev.id, ev.n, ev.t, true);
          this.slots.set(ev.s, ns);
          this.hatchOpen = 1;
          break;
        }
        case 'v': if (s) this.react(s, ev); break;
        case 'q': if (s) { s.mode = 'queue'; s.queuePos = ev.pos; } break;
        case 'a': if (s) { s.mode = 'admit'; s.queuePos = 0; this.gateFlash = 1; if (s.id === this.followed) this.float(s, 'admitted', P.green); } break;
        case 'd': if (s) { s.flawless = !!ev.ok; this.retire(s, s.mode === 'queue' ? 'ghost' : 'exit'); } break;
      }
      if (s && s.id === this.followed) inspector.soon();
    },

    retire(s, how) {
      this.slots.delete(s.slot);
      if (how === 'ghost') { s.mode = 'ghost'; this.float(s, 'gave up', P.muted); }
      else if (s.mode !== 'exit' && s.mode !== 'enter') s.mode = 'exit';
      this.leaving.push(s);
    },

    react(s, ev) {
      const cls = ev.f ? (ev.st >= 500 ? 's5' : ev.st === 0 ? 's0' : 's4') : statusClass(ev.st);
      const label = (ev.st || '×') + (ev.c > 1 ? ' ×' + ev.c : '');
      const followed = s.id === this.followed;
      const fx = fxOn();
      switch (cls) {
        case 's2':
          s.vh = -130;
          if (followed) this.float(s, label + ' ' + ev.p, P.green);
          if (fx) this.burst(s.x, s.y - 12 * this.unit, P.green, 3, 45);
          break;
        case 's3':
          s.vh = -170; s.dir *= Math.random() < 0.3 ? -1 : 1;
          if (followed) this.float(s, '↪ ' + label + ' ' + ev.p, P.cyan);
          break;
        case 's4':
          s.stumble = 0.6; this.float(s, '? ' + label, P.yellow);
          break;
        case 's5':
          s.daze = 1.3; s.vh = -150; s.x -= s.dir * 10 * this.unit;
          this.float(s, label, P.red, true);
          if (fx) this.burst(s.x, s.y - 14 * this.unit, P.red, 16, 140);
          break;
        default:
          s.glitch = 0.9; this.float(s, '× no response', P.purple);
      }
      s.flash = 0.35; s.flashColor = { s2: P.green, s3: P.cyan, s4: P.yellow, s5: P.red, s0: P.purple }[cls];
      if (followed) inspector.soon();
    },

    reconcile(stage) {
      const seen = new Set();
      for (const e of stage) {
        seen.add(e.s);
        let s = this.slots.get(e.s);
        if (!s || s.id !== e.id) {
          if (s) this.retire(s, 'exit');
          s = new Sprite(this, e.s, e.id, e.n, e.t, false);
          this.slots.set(e.s, s);
        }
        if (e.state === 'queued') { s.mode = 'queue'; s.queuePos = e.pos || 0; }
        else if (s.mode === 'queue') s.mode = 'admit';
      }
      for (const [slot, s] of this.slots) if (!seen.has(slot)) this.retire(s, 'exit');
    },

    float(s, text, color, big) {
      if (this.floaters.length > 140) this.floaters.shift();
      this.floaters.push({ x: s.x, y: s.y - 30 * this.unit * this.depth(s.y), text, color, t: 0, life: big ? 1.6 : 1.1, big });
    },

    burst(x, y, color, n, speed) {
      for (let i = 0; i < n && this.particles.length < 700; i++) {
        const a = rand(0, Math.PI * 2), v = rand(0.3, 1) * speed;
        this.particles.push({ x, y, vx: Math.cos(a) * v, vy: Math.sin(a) * v - speed * 0.4, color, t: 0, life: rand(0.5, 1), size: rand(1.5, 3) });
      }
    },

    update(dt) {
      const u = this.unit;
      if (fxOn()) this.gridPhase = (this.gridPhase + dt * 0.55) % 1;
      this.hatchOpen = Math.max(0, this.hatchOpen - dt * 1.6);
      this.gateFlash = Math.max(0, this.gateFlash - dt * 2);

      const queued = [...this.slots.values()].filter((s) => s.mode === 'queue').sort((a, b) => a.queuePos - b.queuePos);
      this.gateGlow = clamp(this.gateGlow + (queued.length ? dt * 2 : -dt), 0, 1);
      queued.forEach((s, i) => { s.qx = this.gateX - 22 * u - i * 11 * u; s.qy = this.queueY + (i % 2) * 14 * u; s.qrank = i; });

      for (const s of this.all()) {
        s.flash = Math.max(0, s.flash - dt);
        s.glitch = Math.max(0, s.glitch - dt);
        if (s.vh || s.hop < 0) { s.vh += 900 * dt; s.hop += s.vh * dt; if (s.hop >= 0) { s.hop = 0; s.vh = 0; } }
        const speed = s.speed * u * this.depth(s.y);
        switch (s.mode) {
          case 'fall':
            s.vy += 700 * dt; s.y += s.vy * dt;
            if (s.y >= s.lane) { s.y = s.lane; s.mode = 'walk'; if (fxOn()) this.burst(s.x, s.y, P.muted, 4, 30); }
            break;
          case 'walk':
            if (s.daze > 0) { s.daze -= dt; break; }
            if (s.stumble > 0) { s.stumble -= dt; break; }
            s.x += s.dir * speed * dt; s.walked += speed * dt;
            if (s.x < this.xMin) { s.x = this.xMin; s.dir = 1; }
            if (s.x > this.xMax) { s.x = this.xMax; s.dir = -1; }
            if (Math.random() < dt * 0.08) s.dir *= -1;
            s.y += (s.lane - s.y) * Math.min(1, dt * 2);
            break;
          case 'queue': case 'admit': case 'exit': {
            let tx, ty;
            if (s.mode === 'queue') { tx = s.qx ?? this.gateX; ty = s.qy ?? this.queueY; }
            else if (s.mode === 'admit') { tx = this.gateX + 36 * u; ty = s.lane; }
            else { tx = this.exitX; ty = this.exitY; }
            const dx = tx - s.x, dy = ty - s.y, dist = Math.hypot(dx, dy);
            const step = Math.max(speed, 40 * u) * (s.mode === 'exit' ? 1.6 : 1.2) * dt;
            if (dist > step) {
              s.x += (dx / dist) * step; s.y += (dy / dist) * step; s.walked += step;
              s.dir = dx >= 0 ? 1 : -1;
            } else {
              s.x = tx; s.y = ty;
              if (s.mode === 'admit') { s.mode = 'walk'; s.dir = 1; }
              else if (s.mode === 'exit') { s.mode = 'enter'; s.t = 0; this.exitGlow = 1; }
            }
            break;
          }
          case 'enter':
            s.t += dt; s.alpha = 1 - s.t / 0.55; s.shrink = 1 - s.t * 0.6;
            if (s.t >= 0.55) {
              s.done = true;
              if (s.flawless) { this.float(s, 'saved', P.green); if (fxOn()) this.burst(this.exitX, this.exitY - 20 * u, P.green, 12, 70); }
            }
            break;
          case 'ghost':
            s.t = (s.t || 0) + dt; s.y -= 28 * u * dt; s.x += Math.sin(s.t * 5) * 12 * dt; s.alpha = 1 - s.t / 1.8;
            if (s.t >= 1.8) s.done = true;
            break;
        }
      }
      this.exitGlow = Math.max(0, this.exitGlow - dt * 1.5);
      this.leaving = this.leaving.filter((s) => !s.done);
      for (const p of this.particles) { p.t += dt; p.vy += 260 * dt; p.x += p.vx * dt; p.y += p.vy * dt; }
      this.particles = this.particles.filter((p) => p.t < p.life);
      for (const f of this.floaters) f.t += dt;
      this.floaters = this.floaters.filter((f) => f.t < f.life);
    },

    draw() {
      const c = this.ctx, W = this.W, H = this.H;
      if (!W || !this.bg) return;
      c.setTransform(1, 0, 0, 1, 0, 0);
      c.drawImage(this.bg, 0, 0);
      c.setTransform(this.dpr, 0, 0, this.dpr, 0, 0);
      this.drawGrid(c, W, H);
      this.drawHatch(c);
      this.drawGate(c);
      this.drawExit(c);
      for (const s of [...this.all()].sort((a, b) => a.y - b.y)) this.drawSprite(c, s);
      for (const p of this.particles) {
        c.globalAlpha = 1 - p.t / p.life; c.fillStyle = p.color;
        c.fillRect(p.x, p.y, p.size * this.unit, p.size * this.unit);
      }
      c.globalAlpha = 1; c.textAlign = 'center';
      for (const f of this.floaters) {
        const k = f.t / f.life;
        c.globalAlpha = k < 0.7 ? 1 : 1 - (k - 0.7) / 0.3;
        c.font = `700 ${Math.round((f.big ? 14 : 11) * this.unit)}px ui-monospace, Menlo, monospace`;
        c.fillStyle = f.color;
        if (P.dark) { c.shadowColor = f.color; c.shadowBlur = 6; }
        c.fillText(f.text, f.x, f.y - k * 26 * this.unit);
        c.shadowBlur = 0;
      }
      c.globalAlpha = 1;
      if (this.hover) this.drawTag(c, this.hover, P.text);
      const followed = this.followed && [...this.all()].find((s) => s.id === this.followed);
      if (followed) this.drawTag(c, followed, P.yellow);
    },

    drawGrid(c, W, H) {
      const hz = this.horizon, fh = H - hz, cx = W / 2;
      c.save(); c.strokeStyle = P.grid; c.lineWidth = 1;
      if (P.dark) { c.shadowColor = P.grid; c.shadowBlur = 4; }
      const lines = 14;
      for (let k = 0; k < lines; k++) {
        const d = (k + this.gridPhase) / lines;
        const y = hz + fh * Math.pow(d, 2.2);
        c.globalAlpha = 0.12 + 0.55 * d;
        c.beginPath(); c.moveTo(0, y); c.lineTo(W, y); c.stroke();
      }
      const spread = W / 14;
      for (let i = -16; i <= 16; i++) {
        c.globalAlpha = 0.35;
        c.beginPath(); c.moveTo(cx + i * spread * 0.1, hz); c.lineTo(cx + i * spread * 1.6, H); c.stroke();
      }
      c.restore();
    },

    drawHatch(c) {
      const u = this.unit, x = this.hatchX, y = this.hatchY, w = 46 * u, h = 16 * u;
      c.save(); c.strokeStyle = P.pink; c.lineWidth = 2;
      if (P.dark) { c.shadowColor = P.magenta; c.shadowBlur = 10; }
      c.fillStyle = P.dark ? 'rgba(20,12,30,.85)' : 'rgba(255,255,255,.8)';
      c.fillRect(x - w / 2, y - h - 4 * u, w, h); c.strokeRect(x - w / 2, y - h - 4 * u, w, h);
      const open = this.hatchOpen, fw = (w / 2) * (1 - open * 0.8);
      c.fillStyle = P.pink; c.globalAlpha = 0.9;
      c.fillRect(x - w / 2, y - 4 * u, fw, 3 * u); c.fillRect(x + w / 2 - fw, y - 4 * u, fw, 3 * u);
      c.globalAlpha = 1; c.shadowBlur = 0;
      c.font = `700 ${Math.round(9 * u)}px ui-monospace, Menlo, monospace`; c.textAlign = 'center';
      c.fillStyle = P.dark ? '#fff' : P.pink; c.fillText('ENTRANCE', x, y - h - 8 * u);
      c.restore();
    },

    drawExit(c) {
      const u = this.unit, x = this.exitX, y = this.exitY, w = 30 * u, h = 44 * u, t = performance.now() / 1000;
      c.save();
      const glow = 0.6 + 0.4 * Math.sin(t * 3) * 0.3 + this.exitGlow * 0.5;
      const portal = c.createLinearGradient(0, y - h, 0, y);
      portal.addColorStop(0, P.yellow); portal.addColorStop(0.5, P.orange); portal.addColorStop(1, P.magenta);
      c.globalAlpha = 0.35 + glow * 0.4; c.fillStyle = portal;
      c.beginPath(); c.moveTo(x - w / 2, y); c.lineTo(x - w / 2, y - h + w / 2);
      c.arc(x, y - h + w / 2, w / 2, Math.PI, 0); c.lineTo(x + w / 2, y); c.closePath(); c.fill();
      c.globalAlpha = 1; c.strokeStyle = P.yellow; c.lineWidth = 2;
      if (P.dark) { c.shadowColor = P.orange; c.shadowBlur = 14 * glow; }
      c.stroke(); c.shadowBlur = 0;
      [-1, 1].forEach((side) => {
        const tx = x + side * (w / 2 + 7 * u), ty = y - h * 0.62, f = 4 * u + Math.sin(t * 13 + side) * 1.5 * u;
        c.fillStyle = P.orange; c.beginPath(); c.moveTo(tx - 3 * u, ty); c.lineTo(tx, ty - f * 2); c.lineTo(tx + 3 * u, ty); c.fill();
        c.fillStyle = P.muted; c.fillRect(tx - 1 * u, ty, 2 * u, 10 * u);
      });
      c.font = `700 ${Math.round(9 * u)}px ui-monospace, Menlo, monospace`; c.textAlign = 'center';
      c.fillStyle = P.dark ? '#fff' : P.magenta; c.fillText('EXIT', x, y - h - 6 * u);
      c.restore();
    },

    drawGate(c) {
      if (this.gateGlow <= 0.01) return;
      const u = this.unit, x = this.gateX, y = this.queueY + 8 * u, h = 40 * u;
      c.save(); c.globalAlpha = this.gateGlow;
      c.strokeStyle = this.gateFlash > 0 ? P.green : P.orange; c.lineWidth = 3;
      if (P.dark) { c.shadowColor = c.strokeStyle; c.shadowBlur = 10 + this.gateFlash * 20; }
      c.beginPath(); c.moveTo(x, y); c.lineTo(x, y - h); c.lineTo(x + 18 * u, y - h); c.lineTo(x + 18 * u, y); c.stroke();
      c.beginPath(); c.moveTo(x, y - h * 0.5); c.lineTo(x + 18 * u, y - h * (0.5 + 0.15 * Math.sin(performance.now() / 300))); c.stroke();
      c.shadowBlur = 0;
      c.font = `700 ${Math.round(9 * u)}px ui-monospace, Menlo, monospace`; c.textAlign = 'center';
      c.fillStyle = P.orange; c.fillText('WAITING ROOM', x + 9 * u, y - h - 6 * u);
      c.restore();
    },

    drawSprite(c, s) {
      const d = this.depth(s.y) * this.unit * (s.shrink || 1), px = 2.4 * d;
      const x = s.x, y = s.y + s.hop * d;
      c.save();
      c.globalAlpha = clamp(s.alpha, 0, 1) * (s.mode === 'ghost' ? 0.55 : 1);
      if (s.mode !== 'fall' && s.mode !== 'ghost') {
        c.fillStyle = 'rgba(0,0,0,.28)';
        c.beginPath(); c.ellipse(x, s.y + 1, 7 * d, 2.2 * d, 0, 0, Math.PI * 2); c.fill();
      }
      if (s.id === this.followed) {
        c.strokeStyle = P.yellow; c.lineWidth = 2;
        if (P.dark) { c.shadowColor = P.yellow; c.shadowBlur = 10; }
        c.beginPath(); c.ellipse(x, s.y + 1, 12 * d, 4 * d, 0, 0, Math.PI * 2); c.stroke();
        c.shadowBlur = 0;
      }
      const moving = s.mode === 'walk' || s.mode === 'exit' || s.mode === 'admit' || (s.mode === 'queue' && Math.hypot((s.qx ?? s.x) - s.x, (s.qy ?? s.y) - s.y) > 1);
      const legs = s.mode === 'fall' ? SPRITE.legs[2] : moving && s.daze <= 0 && s.stumble <= 0
        ? SPRITE.legs[Math.floor(s.walked / (5 * d)) % 2] : SPRITE.legs[2];
      const rows = SPRITE.top.concat(legs);
      const colors = { H: P.hair, S: P.skin, B: s.flash > 0 ? s.flashColor : P.robe, L: P.shoe };
      if (s.mode === 'ghost') { colors.H = colors.S = colors.B = colors.L = P.muted; }
      const ox = x - 4 * px, oy = y - rows.length * px;
      const draw = (dx, tint) => {
        for (let r = 0; r < rows.length; r++) {
          const row = rows[r];
          for (let i = 0; i < 8; i++) {
            const ch = row[s.dir > 0 ? i : 7 - i];
            if (ch === '.') continue;
            c.fillStyle = tint || colors[ch];
            c.fillRect(Math.round(ox + i * px + dx), Math.round(oy + r * px), Math.ceil(px), Math.ceil(px));
          }
        }
      };
      if (s.glitch > 0) {
        const j = rand(-3, 3) * d;
        c.globalAlpha *= 0.7; draw(j - 2 * d, P.cyan); draw(j + 2 * d, P.magenta); c.globalAlpha /= 0.7;
        draw(j);
      } else { draw(0); }

      if (s.daze > 0) {
        const t = performance.now() / 180;
        c.fillStyle = P.yellow;
        for (let i = 0; i < 3; i++) {
          const a = t + (i * Math.PI * 2) / 3;
          c.fillRect(x + Math.cos(a) * 7 * d - d, oy - 4 * d + Math.sin(a) * 2 * d, 2 * d, 2 * d);
        }
      }
      if (s.mode === 'queue' && s.queuePos && (s.qrank < 5 || s.id === this.followed)) {
        const label = '#' + fmtInt(s.queuePos);
        c.font = `700 ${Math.round(9 * this.unit)}px ui-monospace, Menlo, monospace`;
        const tw = c.measureText(label).width + 8;
        c.fillStyle = P.orange; c.globalAlpha = 0.9;
        c.fillRect(x - tw / 2, oy - 16 * d, tw, 12 * this.unit);
        c.globalAlpha = 1; c.fillStyle = '#1d1727'; c.textAlign = 'center';
        c.fillText(label, x, oy - 16 * d + 9 * this.unit);
      }
      c.restore();
    },

    drawTag(c, s, color) {
      const d = this.depth(s.y) * this.unit, top = s.y + s.hop * d - 10 * 2.4 * d - 10 * this.unit;
      c.save();
      c.font = `600 ${Math.round(11 * this.unit)}px -apple-system, "Segoe UI", sans-serif`;
      c.textAlign = 'center';
      const w = c.measureText(s.name).width + 12;
      c.fillStyle = P.dark ? 'rgba(20,14,32,.85)' : 'rgba(255,255,255,.92)';
      c.fillRect(s.x - w / 2, top - 14 * this.unit, w, 17 * this.unit);
      c.strokeStyle = color; c.lineWidth = 1; c.strokeRect(s.x - w / 2, top - 14 * this.unit, w, 17 * this.unit);
      c.fillStyle = color; c.fillText(s.name, s.x, top - 1.5 * this.unit);
      c.restore();
    },

    onPointer(e, click) {
      const r = this.canvas.getBoundingClientRect();
      const x = e.clientX - r.left, y = e.clientY - r.top;
      let best = null, bestD = 22 * this.unit;
      for (const s of this.slots.values()) {
        const d = this.depth(s.y) * this.unit;
        const dist = Math.hypot(s.x - x, s.y - 12 * d - y);
        if (dist < bestD) { best = s; bestD = dist; }
      }
      this.hover = best;
      this.canvas.style.cursor = best ? 'pointer' : 'crosshair';
      if (click && best) inspector.follow(best.id);
    },

    randomSprite() {
      const all = [...this.slots.values()].filter((s) => s.mode !== 'fall');
      return all.length ? all[Math.floor(Math.random() * all.length)] : null;
    },
  };

  // ── lemming inspector ────────────────────────────────────────────────────
  const inspector = {
    id: null, timer: 0, pending: 0, life: null, shown: new Set(),

    follow(id) {
      this.id = id; scene.followed = id; this.life = null; this.shown = new Set();
      setText('inspector-hint', 'following');
      clearInterval(this.timer);
      this.timer = setInterval(() => this.refresh(), 1000);
      this.refresh();
    },
    release() {
      this.id = null; scene.followed = null; this.life = null;
      clearInterval(this.timer);
      setText('inspector-hint', 'click a lemming');
      this.renderEmpty('Click any lemming on the terrain to follow its life.');
    },
    followRandom() {
      const s = scene.randomSprite();
      if (s) this.follow(s.id);
      else this.renderEmpty('No lemmings are on the terrain right now.');
    },
    soon() {
      if (this.pending) return;
      this.pending = setTimeout(() => { this.pending = 0; this.refresh(); }, 250);
    },
    async refresh() {
      const id = this.id;
      if (!id) return;
      try {
        const r = await fetch('/api/lemming?id=' + encodeURIComponent(id), { cache: 'no-store' });
        if (id !== this.id) return;
        if (r.status === 404) { this.renderEmpty('That lemming is no longer tracked — its life ended a while ago.'); clearInterval(this.timer); return; }
        if (!r.ok) return;
        this.life = await r.json();
        this.render(this.life);
        if (this.life.state === 'home' || this.life.state === 'gone') clearInterval(this.timer);
      } catch (e) {}
    },
    renderEmpty(message) {
      const body = $('inspector-body');
      body.replaceChildren();
      const empty = el('div', 'empty');
      const pix = document.querySelector('.pix');
      if (pix) empty.append(pix.cloneNode(true));
      empty.append(el('p', null, message));
      const b = el('button', 'btn', 'follow a random lemming');
      b.type = 'button'; b.dataset.action = 'follow-random';
      empty.append(b);
      body.append(empty);
    },
    render(l) {
      const body = $('inspector-body');
      const frag = document.createDocumentFragment();

      const who = el('div', 'who');
      const names = el('div');
      const numTag = l.number ? 'Lemming #' + fmtInt(l.number) + ' · ' : '';
      names.append(el('h3', null, l.name), el('div', 'id', numTag + '#' + l.id.slice(0, 8) + ' · terrain ' + l.terrain + ', pack ' + l.pack));
      const stateLabel = { walking: 'walking', queued: 'queued #' + fmtInt(l.queue_pos), home: 'home safe', gone: 'gone' }[l.state] || l.state;
      who.append(names, el('span', 'state ' + l.state, stateLabel));
      frag.append(who);

      const badges = el('div', 'badges');
      if (l.role) badges.append(el('span', 'badge role-' + l.role, l.role));
      if (l.plan_name) badges.append(el('span', 'badge plan-badge', 'plan: ' + l.plan_name));
      [l.persona, l.language && l.language.split(',')[0]].filter(Boolean).forEach((b) => badges.append(el('span', 'badge', b)));
      frag.append(badges);

      const end = l.died || serverNow();
      const vitals = el('div', 'vitals');
      [[fmtClock(end - l.born), 'age'], [fmtInt(l.visits), 'pages'], [fmtInt(l.failed), 'failed'],
        [l.history.length ? fmtMs(l.history.reduce((a, v) => a + v.ms, 0) / l.history.length) : '—', 'avg page']]
        .forEach(([v, k]) => { const d = el('div'); d.append(el('b', null, v), el('span', null, k)); vitals.append(d); });
      frag.append(vitals);

      if (l.died) {
        const home = l.state === 'home';
        const why = {
          lifespan: 'its time ran out',
          'page-limit': 'it read enough pages',
          'plan-complete': 'it completed the plan',
          'plan-failed': 'it stopped after a plan failure',
          cancelled: 'the run was stopped',
        }[l.exit] || l.exit || 'it left';
        frag.append(el('div', 'epitaph ' + (home ? 'home' : 'gone'),
          (home ? '✓ Made it home without a single failed page — ' : '✗ Left with ' + fmtInt(l.failed) + ' failed page' + (l.failed === 1 ? '' : 's') + ' — ') + why + '.'));
      }

      const list = el('ol', 'life');
      const hist = l.history.slice().reverse();
      const slowest = Math.max(1, ...hist.map((v) => v.ms));
      for (const v of hist) {
        const li = el('li', (v.f ? 'failed' : '') + (this.shown.has(v.n) ? '' : ' fresh'));
        this.shown.add(v.n);
        li.append(el('span', 'n', '#' + v.n));
        const pathEl = el('span', 'path');
        if (v.m) {
          const m = String(v.m).toUpperCase();
          pathEl.append(el('span', 'method-badge ' + methodClass(m), m));
        }
        pathEl.append(document.createTextNode((v.step ? v.step + ' · ' : '') + v.p));
        li.append(pathEl);
        li.append(el('span', 'chip ' + (v.c ? 's0' : statusClass(v.s)), v.c ? 'cut' : String(v.s || '×')));
        if (v.title) li.append(el('span', 'title', v.title));
        const timing = el('span', 'timing');
        const bar = el('span', 'bar');
        const total = el('i'); total.style.width = clamp((v.ms / slowest) * 100, 1, 100) + '%';
        const ttfb = el('i', 'ttfb'); ttfb.style.width = clamp((v.ttfb / slowest) * 100, 0, 100) + '%';
        bar.append(total, ttfb);
        timing.append(bar, el('span', null, fmtMs(v.ms) + (v.q ? ' · queued ' + fmtMs(v.q) : '') + (v.hops ? ' · ' + v.hops + ' redirect' + (v.hops > 1 ? 's' : '') : '')));
        li.append(timing);
        if (v.why || v.artifact_id) {
          const whyRow = el('span', 'why');
          if (v.why) whyRow.append(el('span', null, v.why));
          if (v.artifact_id) {
            const abtn = el('button', 'btn sm', 'inspect screenshot');
            abtn.type = 'button'; abtn.dataset.openArtifact = v.artifact_id;
            whyRow.append(abtn);
          }
          li.append(whyRow);
        }
        list.append(li);
      }
      if (!hist.length) list.append(el('li', null, 'Waiting for its first page…'));
      if (l.omitted) list.append(el('li', 'muted', fmtInt(l.omitted) + ' earlier pages not shown'));
      frag.append(list);

      const actions = el('div', 'inspector-actions');
      const next = el('button', 'btn', 'follow another'); next.type = 'button'; next.dataset.action = 'follow-random';
      const release = el('button', 'btn ghost', 'let go'); release.type = 'button'; release.dataset.action = 'release';
      actions.append(next, release);
      frag.append(actions);

      body.replaceChildren(frag);
    },
  };

  // ── live error forensics gallery & 4-panel modal ─────────────────────────
  const forensicsUI = {
    items: [],
    byID: new Map(),
    stats: null,
    filterStatus: 'all',
    filterKind: 'all',
    query: '',
    seenIDs: new Set(),
    activeID: null,
    activeDetail: null,
    activeTab: 'screenshot',
    selectedTriage: 'unreviewed',

    loadInitial(list, stats) {
      this.items = [];
      this.byID.clear();
      for (const s of list || []) {
        this.byID.set(s.id, s);
        this.items.push(s);
        this.seenIDs.add(s.id);
      }
      if (stats) this.applyStats(stats);
      this.renderGrid();
    },

    onArtifact(payload) {
      const s = payload && payload.summary;
      if (!s || !s.id) return;
      if (!this.byID.has(s.id)) {
        this.byID.set(s.id, s);
        this.items.unshift(s);
      } else {
        Object.assign(this.byID.get(s.id), s);
      }
      if (payload.stats) this.applyStats(payload.stats);
      this.renderGrid();
    },

    onReviewUpdate(upd) {
      if (!upd || !upd.id) return;
      const s = this.byID.get(upd.id);
      if (s) {
        s.review_status = upd.review_status;
        s.review_note = upd.review_note || '';
      }
      if (this.activeDetail && this.activeDetail.id === upd.id) {
        this.activeDetail.review_status = upd.review_status;
        this.activeDetail.review_note = upd.review_note || '';
        this.selectedTriage = upd.review_status;
        this.syncTriageUI(true);
      }
      if (upd.stats) this.applyStats(upd.stats);
      this.renderGrid();
    },

    applyStats(st) {
      if (!st) return;
      this.stats = st;
      setText('artifacts-count', fmtInt(st.captured));
      setText('artifacts-sub', fmtInt(st.with_screenshots) + ' screenshots · ' + fmtInt(st.unreviewed) + ' unreviewed');
      $('artifacts-kpi').className = 'kpi ' + (st.bug ? 'red' : st.captured ? 'yellow' : 'green');
      const bits = [
        st.mode || 'http-only',
        st.browser ? '(' + st.browser + ')' : '',
        fmtInt(st.captured) + ' captured',
        fmtInt(st.bug) + ' bugs',
        fmtInt(st.flaky) + ' flaky',
        st.deduplicated ? fmtInt(st.deduplicated) + ' deduped' : '',
      ].filter(Boolean);
      setText('forensics-meta', bits.join(' · '));
    },

    filtered() {
      const q = this.query.trim().toLowerCase();
      return this.items.filter((s) => {
        if (this.filterStatus !== 'all' && s.review_status !== this.filterStatus) return false;
        if (this.filterKind === '5xx' && !(s.status_code >= 500 && s.status_code < 600)) return false;
        if (this.filterKind === '4xx' && !(s.status_code >= 400 && s.status_code < 500)) return false;
        if (this.filterKind === 'js' && !(s.console_errors > 0 || (s.trigger_reason || '').startsWith('js'))) return false;
        if (this.filterKind === 'check' && !((s.trigger_reason || '').startsWith('check:') || s.trigger_reason === 'not-blank')) return false;
        if (q) {
          const hay = ((s.path || '') + ' ' + (s.error_headline || '') + ' ' + (s.lemming_name || '') + ' ' + (s.trigger_reason || '')).toLowerCase();
          if (!hay.includes(q)) return false;
        }
        return true;
      });
    },

    renderGrid() {
      const grid = $('artifact-grid');
      const list = this.filtered();
      if (!list.length) {
        const msg = this.items.length
          ? 'No artifacts match the active filters.'
          : 'No error artifacts captured yet. When a lemming hits a failure, its screenshot, session state, cookie jar, JS console, and extracted error body stream here live.';
        grid.replaceChildren(el('div', 'artifact-empty', msg));
        return;
      }

      const frag = document.createDocumentFragment();
      for (const s of list) {
        const fresh = !this.seenIDs.has(s.id);
        this.seenIDs.add(s.id);
        const card = el('button', 'artifact-card' + (fresh ? ' fresh' : ''));
        card.type = 'button';
        card.dataset.openArtifact = s.id;

        const thumb = el('div', 'artifact-thumb');
        if (s.has_screenshot && s.image_url) {
          const img = document.createElement('img');
          img.src = s.image_url;
          img.alt = 'Screenshot of ' + s.path + ' for Lemming #' + s.lemming_number;
          img.loading = 'lazy';
          thumb.append(img);
        } else {
          thumb.append(el('div', 'artifact-thumb-placeholder', (s.status_code || 'ERR') + ' · ' + (s.capture_mode || 'http-only') + '\n' + (s.trigger_reason || '')));
        }
        card.append(thumb);

        const body = el('div', 'artifact-card-body');
        const top = el('div', 'artifact-card-top');
        top.append(
          el('span', 'chip ' + statusClass(s.status_code), s.status_code ? String(s.status_code) : 'ERR'),
          el('span', 'rev-pill rev-' + (s.review_status || 'unreviewed'), s.review_status || 'unreviewed')
        );
        body.append(top);
        body.append(el('div', 'artifact-path', s.path || '/'));
        body.append(el('div', 'artifact-headline', s.error_headline || s.trigger_reason || 'Failure captured'));

        const meta = el('div', 'artifact-meta');
        meta.append(el('span', null, 'Lemming #' + fmtInt(s.lemming_number) + ' · ' + (s.lemming_name || '')));
        const badges = el('span');
        if (s.console_errors > 0) badges.append(el('span', 'js-badge', s.console_errors + ' JS err · '));
        badges.append(document.createTextNode(s.cookie_count + ' cookies'));
        meta.append(badges);
        body.append(meta);

        card.append(body);
        frag.append(card);
      }
      grid.replaceChildren(frag);
    },

    async open(id) {
      this.activeID = id;
      $('artifact-modal').hidden = false;
      $('modal-body').replaceChildren(el('p', 'muted', 'Loading artifact…'));
      setText('triage-feedback', '');
      try {
        const r = await fetch('/api/artifacts/' + encodeURIComponent(id), { cache: 'no-store' });
        if (!r.ok) { $('modal-body').replaceChildren(el('p', 'muted', 'Artifact not available.')); return; }
        this.activeDetail = await r.json();
        this.selectedTriage = this.activeDetail.review_status || 'unreviewed';
        this.renderModalHeader();
        this.syncTriageUI();
        $('modal-body').scrollTop = 0;
        this.renderTab();
      } catch (e) {
        $('modal-body').replaceChildren(el('p', 'muted', 'Failed to load artifact details.'));
      }
    },

    close() {
      $('artifact-modal').hidden = true;
      this.activeID = null;
      this.activeDetail = null;
    },

    step(delta) {
      const list = this.filtered();
      if (!list.length || !this.activeID) return;
      const idx = list.findIndex((s) => s.id === this.activeID);
      if (idx < 0) return;
      const nextIdx = (idx + delta + list.length) % list.length;
      this.open(list[nextIdx].id);
    },

    renderModalHeader() {
      const a = this.activeDetail;
      if (!a) return;
      const chip = $('modal-status');
      chip.className = 'chip ' + statusClass(a.status_code);
      chip.textContent = a.status_code ? String(a.status_code) : 'ERR';
      setText('modal-title', a.path || '/');
      setText('modal-sub', 'Artifact #' + a.sequence + ' · Lemming #' + fmtInt(a.session.lemming_number) + ' ' + a.session.lemming_name + ' · ' + a.trigger_reason + ' · ' + a.capture_mode);
    },

    syncTriageUI(preserveInput) {
      $('triage-buttons').querySelectorAll('[data-triage]').forEach((b) => {
        b.classList.toggle('active', b.dataset.triage === this.selectedTriage);
      });
      const noteEl = $('triage-note');
      if (this.activeDetail && (!preserveInput || document.activeElement !== noteEl)) {
        noteEl.value = this.activeDetail.review_note || '';
      }
    },

    async saveTriage() {
      const id = this.activeID;
      if (!id) return;
      const status = this.selectedTriage;
      const note = $('triage-note').value.trim();
      setText('triage-feedback', 'saving…');
      try {
        const r = await fetch('/api/artifacts/' + encodeURIComponent(id) + '/review', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ status, note }),
        });
        if (!r.ok) {
          if (this.activeID === id) setText('triage-feedback', 'save failed');
          return;
        }
        const upd = await r.json();
        this.onReviewUpdate(upd);
        if (this.activeID === id) setText('triage-feedback', '✓ saved');
      } catch (e) {
        if (this.activeID === id) setText('triage-feedback', 'network error');
      }
    },

    setTab(tab) {
      this.activeTab = tab;
      document.querySelectorAll('.modal-tabs .tab-btn').forEach((b) => {
        const active = b.dataset.tab === tab;
        b.classList.toggle('active', active);
        b.setAttribute('aria-selected', String(active));
      });
      $('modal-body').scrollTop = 0;
      this.renderTab();
    },

    renderTab() {
      const body = $('modal-body');
      const a = this.activeDetail;
      if (!a) return;
      const frag = document.createDocumentFragment();

      if (this.activeTab === 'screenshot') {
        const wrap = el('div', 'modal-shot-wrap');
        if (a.image_url && a.screenshot) {
          const img = document.createElement('img');
          img.src = a.image_url;
          img.alt = 'Full screenshot of ' + a.path;
          img.addEventListener('click', () => img.classList.toggle('zoomed'));
          wrap.append(img);
          const bar = el('div', 'modal-shot-bar');
          bar.append(el('span', 'mono', a.screenshot.width + '×' + a.screenshot.height + ' · ' + a.screenshot.mime_type + ' · ' + fmtInt(a.screenshot.bytes) + ' B · sha256:' + (a.screenshot.sha256 || '').slice(0, 12)));
          const dl = el('a', 'btn sm', 'download image');
          dl.href = a.image_url;
          dl.download = 'lemming-' + a.session.lemming_number + '-' + a.id + (a.screenshot.mime_type === 'image/png' ? '.png' : '.jpg');
          bar.append(dl);
          wrap.append(bar);
        } else {
          wrap.append(el('p', 'muted', 'No screenshot image was captured for this artifact (' + a.capture_mode + (a.capture_warning ? ': ' + a.capture_warning : '') + ').'));
        }
        frag.append(wrap);
      } else if (this.activeTab === 'session') {
        const s = a.session;
        const tbl = el('table', 'kv-table');
        const navBits = [
          s.navigation_mode || '—',
          s.role ? 'role ' + s.role : '',
          s.plan_name ? 'plan "' + s.plan_name + '"' : '',
          s.plan_step ? 'step "' + s.plan_step + '"' : '',
          s.method ? String(s.method).toUpperCase() : '',
        ].filter(Boolean);
        const rows = [
          ['Lemming Number', '#' + fmtInt(s.lemming_number)],
          ['Name / ID', s.lemming_name + ' (' + s.lemming_id + ')'],
          ['Origin / Source', 'Terrain ' + s.terrain + ', Pack ' + s.pack + ' · ' + s.source],
          ['Persona', s.persona + ' · ' + s.language],
          ['User-Agent', s.user_agent],
          ['Navigation', navBits.join(' · ')],
          ['Visit Sequence', '#' + s.visit_sequence + ' (total ' + s.total_visits + ', failed ' + s.failed_visits + ', age ' + fmtMs(s.session_age_ms) + ')'],
          ['Waiting Room', s.in_waiting_room ? 'queued at #' + s.queue_position : 'not queued'],
          ['Referrer', s.referrer || '—'],
          ['Recent Path Trail', (s.recent_trail || []).join(' → ') || '—'],
        ];
        rows.forEach(([k, v]) => {
          const tr = el('tr');
          tr.append(el('th', null, k), el('td', 'mono', String(v)));
          tbl.append(tr);
        });
        frag.append(tbl);

        const cj = s.cookie_jar || {};
        frag.append(el('div', 'panel-subhead', 'Cookie Jar Status — ' + (cj.health || 'empty') + ' (' + (cj.active_cookies || 0) + ' active, ' + (cj.expired_cookies || 0) + ' expired)'));
        if (a.reveal_cookies) {
          frag.append(el('div', 'reveal-warn', '⚠ -reveal-session-cookies is active on localhost. Cookie values shown below are NEVER written to exported HTML, Markdown, JSON, S3, or email reports.'));
        }
        const cookies = a.portal_cookies || cj.cookies || [];
        if (cookies.length) {
          const ct = el('table', 'kv-table');
          const thead = el('tr');
          ['Name', 'Domain / Path', 'Flags', 'State', 'Size / Fingerprint'].forEach((h) => thead.append(el('th', null, h)));
          if (a.reveal_cookies) thead.append(el('th', null, 'Raw Value'));
          ct.append(thead);
          for (const c of cookies) {
            const tr = el('tr');
            const flags = [c.secure && 'Secure', c.http_only && 'HttpOnly', c.same_site && ('SameSite=' + c.same_site)].filter(Boolean).join(' ');
            const stateStr = c.expired ? 'expired' : (c.session_only ? 'session' : 'active');
            tr.append(
              el('td', 'mono', c.name),
              el('td', 'mono', (c.domain || '') + (c.path || '/')),
              el('td', null, flags || '—'),
              el('td', null, stateStr),
              el('td', 'mono', c.value_bytes + ' B · fp:' + (c.fingerprint || '—'))
            );
            if (a.reveal_cookies) tr.append(el('td', 'mono', c.value || '(empty)'));
            ct.append(tr);
          }
          frag.append(ct);
        } else {
          frag.append(el('p', 'muted', 'Cookie jar was empty when this error occurred.'));
        }
      } else if (this.activeTab === 'error') {
        const eb = a.error_body || {};
        const tbl = el('table', 'kv-table');
        [
          ['Format', eb.format || 'unknown'],
          ['Extracted Summary', eb.summary || '—'],
          ['Headline', eb.headline || '—'],
          ['Page Title', eb.title || '—'],
          ['Error Code', eb.error_code || '—'],
          ['Request / Trace ID', eb.request_id || '—'],
          ['Body Size', fmtInt(eb.body_bytes || 0) + ' B'],
          ['Body SHA-512', (eb.body_sha512 || '').slice(0, 32) || '—'],
        ].forEach(([k, v]) => {
          const tr = el('tr');
          tr.append(el('th', null, k), el('td', 'mono', String(v)));
          tbl.append(tr);
        });
        frag.append(tbl);

        if (eb.details && eb.details.length) {
          frag.append(el('div', 'panel-subhead', 'Extracted Error Details'));
          const ul = el('ul', 'console-list');
          eb.details.forEach((d) => ul.append(el('li', 'console-item mono', d)));
          frag.append(ul);
        }
        if (eb.response_headers && Object.keys(eb.response_headers).length) {
          frag.append(el('div', 'panel-subhead', 'Allowlisted Response Headers'));
          const ht = el('table', 'kv-table');
          Object.entries(eb.response_headers).forEach(([k, v]) => {
            const tr = el('tr');
            tr.append(el('th', null, k), el('td', 'mono', v));
            ht.append(tr);
          });
          frag.append(ht);
        }
        if (eb.stack_trace) {
          frag.append(el('div', 'panel-subhead', 'Extracted Stack Trace'));
          frag.append(el('pre', 'code-block', eb.stack_trace));
        }
        if (eb.body_excerpt) {
          frag.append(el('div', 'panel-subhead', 'Redacted Error Body Excerpt'));
          frag.append(el('pre', 'code-block', eb.body_excerpt));
        }
      } else if (this.activeTab === 'console') {
        const list = a.console || [];
        if (!list.length) {
          frag.append(el('p', 'muted', 'No JavaScript console messages or failed subresources were recorded.'));
        } else {
          const ul = el('ul', 'console-list');
          for (const entry of list) {
            const li = el('li', 'console-item lvl-' + (entry.level || 'log'));
            const top = el('div');
            top.append(el('span', 'console-lvl', entry.level || 'log'), el('span', 'mono', entry.text || ''));
            li.append(top);
            if (entry.source_url) {
              li.append(el('div', 'muted mono', entry.source_url + (entry.line ? ':' + entry.line + (entry.column ? ':' + entry.column : '') : '')));
            }
            if (entry.stack_trace) {
              li.append(el('pre', 'code-block', entry.stack_trace));
            }
            ul.append(li);
          }
          frag.append(ul);
        }
      }

      body.replaceChildren(frag);
    },
  };

  // ── charts ───────────────────────────────────────────────────────────────
  const charts = {
    specs: {}, tip: null,
    draw(id, spec) {
      this.specs[id] = spec;
      const canvas = $(id);
      const r = canvas.getBoundingClientRect();
      if (!r.width) return;
      const dpr = Math.min(window.devicePixelRatio || 1, 2);
      canvas.width = Math.round(r.width * dpr); canvas.height = Math.round(r.height * dpr);
      const c = canvas.getContext('2d');
      c.setTransform(dpr, 0, 0, dpr, 0, 0);
      const W = r.width, H = r.height, L = 44, R = spec.right ? 40 : 10, T = 10, B = 22;
      const pw = W - L - R, ph = H - T - B, xs = spec.xs;
      c.clearRect(0, 0, W, H);
      c.font = '11px ui-monospace, Menlo, monospace';
      if (xs.length < 2) {
        c.fillStyle = P.muted; c.textAlign = 'center'; c.fillText('collecting…', W / 2, H / 2);
        return;
      }
      const nice = (v) => {
        if (v <= 0) return 1;
        const m = Math.pow(10, Math.floor(Math.log10(v / 4))), r2 = v / 4 / m;
        const step = (r2 <= 1 ? 1 : r2 <= 2 ? 2 : r2 <= 5 ? 5 : 10) * m;
        return Math.ceil(v / step) * step;
      };
      const lmax = nice(Math.max(...spec.series.filter((s) => !s.right).flatMap((s) => s.values), ...(spec.hlines || []).map((h) => h.value)));
      const rmax = spec.right ? nice(Math.max(...spec.series.filter((s) => s.right).flatMap((s) => s.values))) : 1;
      const x0 = xs[0], x1 = xs[xs.length - 1] || 1;
      const X = (t) => L + ((t - x0) / Math.max(x1 - x0, 1e-9)) * pw;
      const Y = (v, right) => T + ph - (v / (right ? rmax : lmax)) * ph;

      c.strokeStyle = P.line; c.fillStyle = P.muted; c.lineWidth = 1;
      for (let i = 0; i <= 4; i++) {
        const v = (lmax / 4) * i, y = Y(v);
        c.beginPath(); c.moveTo(L, y); c.lineTo(W - R, y); c.stroke();
        c.textAlign = 'right'; c.fillText(spec.fmt(v), L - 6, y + 4);
        if (spec.right) { c.textAlign = 'left'; c.fillText(spec.rfmt((rmax / 4) * i), W - R + 6, y + 4); }
      }
      c.textAlign = 'center';
      for (let i = 0; i <= 4; i++) {
        const t = x0 + ((x1 - x0) / 4) * i;
        c.fillText(fmtClock(t), X(t), H - 6);
      }

      const barW = Math.max(pw / xs.length - 1, 1);
      for (const s of spec.series) {
        c.save(); c.strokeStyle = s.color; c.fillStyle = s.color; c.lineWidth = 2; c.lineJoin = 'round';
        if (s.kind === 'bars') {
          c.globalAlpha = 0.85;
          s.values.forEach((v, i) => { if (v > 0) c.fillRect(X(xs[i]) - barW / 2, Y(v, s.right), barW, T + ph - Y(v, s.right)); });
        } else {
          c.beginPath();
          s.values.forEach((v, i) => (i ? c.lineTo(X(xs[i]), Y(v, s.right)) : c.moveTo(X(xs[i]), Y(v, s.right))));
          if (s.kind === 'dash') c.setLineDash([6, 5]);
          if (P.dark && s.kind !== 'dash') { c.shadowColor = s.color; c.shadowBlur = 6; }
          c.stroke();
          if (s.kind === 'area') {
            c.shadowBlur = 0; c.lineTo(X(xs[xs.length - 1]), T + ph); c.lineTo(X(xs[0]), T + ph); c.closePath();
            const g = c.createLinearGradient(0, T, 0, T + ph);
            g.addColorStop(0, s.color); g.addColorStop(1, 'transparent');
            c.globalAlpha = 0.22; c.fillStyle = g; c.fill();
          }
        }
        c.restore();
      }
      for (const h of spec.hlines || []) {
        c.save(); c.strokeStyle = h.color; c.setLineDash([4, 4]); c.lineWidth = 1.5;
        c.beginPath(); c.moveTo(L, Y(h.value)); c.lineTo(W - R, Y(h.value)); c.stroke(); c.restore();
      }
      if (spec.hover != null) {
        const i = spec.hover, x = X(xs[i]);
        c.save(); c.strokeStyle = P['line-strong']; c.setLineDash([3, 3]);
        c.beginPath(); c.moveTo(x, T); c.lineTo(x, T + ph); c.stroke(); c.restore();
        for (const s of spec.series) {
          c.fillStyle = s.color; c.beginPath(); c.arc(x, Y(s.values[i], s.right), 3.5, 0, Math.PI * 2); c.fill();
        }
      }
      spec.geom = { L, pw, x0, x1 };
    },
    redraw() { Object.keys(this.specs).forEach((id) => this.draw(id, this.specs[id])); },
    hover(id, e) {
      const spec = this.specs[id];
      if (!spec || !spec.geom || spec.xs.length < 2) return;
      const r = $(id).getBoundingClientRect(), g = spec.geom;
      const t = g.x0 + ((e.clientX - r.left - g.L) / g.pw) * (g.x1 - g.x0);
      let best = 0;
      spec.xs.forEach((x, i) => { if (Math.abs(x - t) < Math.abs(spec.xs[best] - t)) best = i; });
      spec.hover = best;
      this.draw(id, spec);
      if (!this.tip) this.tip = el('div', 'tip');
      const wrap = $(id).parentElement;
      if (this.tip.parentElement !== wrap) wrap.append(this.tip);
      this.tip.replaceChildren(el('b', null, 'at ' + fmtClock(spec.xs[best])));
      for (const s of spec.series) {
        const row = el('span'); const sw = el('i'); sw.style.background = s.color;
        row.append(sw, document.createTextNode(s.label + ': ' + s.tip(s.values[best])));
        this.tip.append(row);
      }
      const x = e.clientX - r.left;
      this.tip.style.left = (x > r.width - 170 ? x - 160 : x + 12) + 'px';
      this.tip.style.top = '8px';
    },
    leave(id) {
      const spec = this.specs[id];
      if (spec) { spec.hover = null; this.draw(id, spec); }
      if (this.tip) this.tip.remove();
    },
    update(live) {
      const tl = (live && live.timeline) || [];
      const xs = tl.map((p) => p.t);
      const width = tl.length > 1 ? Math.max(tl[1].t - tl[0].t, 0.1) : 1;
      const hasQueued = tl.some((p) => (p.queued || 0) > 0);
      const qLeg = $('queued-legend');
      if (qLeg) qLeg.hidden = !hasQueued;
      const trafficSeries = [
        { label: 'visits/s', values: tl.map((p) => p.rps), color: P.cyan, kind: 'area', tip: (v) => v.toFixed(1) },
        { label: 'failures/s', values: tl.map((p) => p.failed / width), color: P.red, kind: 'bars', tip: (v) => v.toFixed(1) },
        { label: 'alive', values: tl.map((p) => p.alive), color: P.yellow, kind: 'dash', right: true, tip: (v) => fmtInt(v) },
      ];
      if (hasQueued) {
        trafficSeries.push({ label: 'queued', values: tl.map((p) => p.queued || 0), color: P.orange, kind: 'dash', right: true, tip: (v) => fmtInt(v) });
      }
      this.draw('chart-traffic', {
        xs, right: true, fmt: (v) => fmtInt(v), rfmt: (v) => fmtInt(v),
        series: trafficSeries,
      });
      const budget = CFG.p95_gate > 0 ? [{ value: CFG.p95_gate * 1000, color: P.red }] : [];
      $('budget-legend').hidden = !budget.length;
      this.draw('chart-latency', {
        xs, fmt: (v) => (v >= 1000 ? (v / 1000).toFixed(1) + 's' : Math.round(v) + 'ms'), hlines: budget,
        series: [
          { label: 'p95', values: tl.map((p) => p.p95_ms), color: P.pink, kind: 'line', tip: fmtMs },
          { label: 'p50', values: tl.map((p) => p.p50_ms), color: P.cyan, kind: 'line', tip: fmtMs },
        ],
      });
    },
  };
  ['chart-traffic', 'chart-latency'].forEach((id) => {
    $(id).addEventListener('pointermove', (e) => charts.hover(id, e));
    $(id).addEventListener('pointerleave', () => charts.leave(id));
  });

  // ── protocol badges, live capacity search, rate, TLS, LB & protocol ops ──
  const PROTO_LABELS = { http: 'HTTP', mcp: 'MCP', jsonrpc: 'JSON-RPC', ws: 'WS', sse: 'SSE', grpc: 'gRPC' };
  function activeProtoKey() {
    const p = String(CFG.protocol || 'http').toLowerCase();
    return PROTO_LABELS[p] ? p : 'http';
  }
  function initProtocolBadge() {
    const key = activeProtoKey();
    const pill = $('proto-pill');
    if (pill) {
      pill.textContent = PROTO_LABELS[key];
      pill.className = 'proto-pill proto-' + key;
    }
    const capPill = $('cap-pill');
    if (capPill) capPill.hidden = !(CFG.capacity_mode || capacityUI.active);
    const ratePill = $('rate-pill');
    if (ratePill) ratePill.hidden = !(CFG.rate_rps > 0);
    const mtlsPill = $('mtls-pill');
    if (mtlsPill) mtlsPill.hidden = !CFG.mutual_tls;
  }

  function fmtConcurrency(total, perTerrain, terrains) {
    if (terrains > 1 && perTerrain > 0) {
      return fmtInt(perTerrain) + ' × ' + fmtInt(terrains) + ' = ' + fmtInt(total);
    }
    return fmtInt(total);
  }

  const capacityUI = {
    active: !!CFG.capacity_mode,
    levels: [],
    best: 0,
    bestPerTerrain: 0,
    terrains: 0,
    done: false,
    bestP95MS: 0,
    bestRPS: 0,
    bestFail: 0,
    points: [],
    geom: null,
    hoverIdx: null,
    tip: null,

    applySnapshot(cap) {
      if (!cap) return;
      this.active = true;
      this.levels = Array.isArray(cap.levels) ? cap.levels.slice() : [];
      this.best = Number(cap.best) || 0;
      this.bestPerTerrain = Number(cap.best_per_terrain) || 0;
      this.terrains = Number(cap.terrains) || 0;
      this.done = !!cap.done;
      this.bestP95MS = Number(cap.best_p95_ms) || 0;
      this.bestRPS = Number(cap.best_rps) || 0;
      this.bestFail = Number(cap.best_failure_rate) || 0;
      this.render();
    },

    onLevel(payload) {
      if (!payload) return;
      if (payload.capacity) {
        this.applySnapshot(payload.capacity);
        return;
      }
      const lvl = payload.level || payload;
      if (!lvl || typeof lvl.concurrency !== 'number') return;
      this.active = true;
      if (this.levels.length >= 256) this.levels.shift();
      this.levels.push(lvl);
      if (lvl.terrains > 1) this.terrains = Number(lvl.terrains) || 0;
      if (lvl.passed && lvl.concurrency > this.best) {
        this.best = lvl.concurrency;
        this.bestPerTerrain = Number(lvl.per_terrain) || 0;
        this.bestP95MS = Number(lvl.p95_ms) || 0;
        this.bestRPS = Number(lvl.rps) || 0;
        this.bestFail = Number(lvl.failure_rate) || 0;
      }
      this.render();
    },

    onDone(snap) {
      this.active = true;
      if (snap && Array.isArray(snap.levels)) {
        this.applySnapshot(Object.assign({}, snap, { done: true }));
        return;
      }
      if (snap) {
        this.best = Number(snap.best ?? snap.concurrency) || 0;
        this.bestPerTerrain = Number(snap.best_per_terrain ?? snap.per_terrain) || 0;
        this.terrains = Number(snap.terrains) || this.terrains;
        this.bestP95MS = Number(snap.best_p95_ms ?? snap.p95_ms) || 0;
        this.bestRPS = Number(snap.best_rps ?? snap.rps) || 0;
        this.bestFail = Number(snap.best_failure_rate ?? snap.failure_rate) || 0;
      }
      this.done = true;
      this.render();
    },

    render() {
      const sec = $('capacity-section');
      const capPill = $('cap-pill');
      if (sec) sec.hidden = !this.active;
      if (capPill) capPill.hidden = !this.active;
      if (!this.active) return;

      const bestLabel = fmtConcurrency(this.best, this.bestPerTerrain, this.terrains);
      const verdict = $('cap-verdict');
      if (verdict) {
        if (this.done) {
          if (this.best > 0) {
            verdict.textContent = 'Confirmed: ' + bestLabel + ' concurrent lemmings';
            verdict.className = 'cap-verdict good';
          } else {
            verdict.textContent = 'No passing level confirmed';
            verdict.className = 'cap-verdict bad';
          }
        } else {
          verdict.textContent = this.best > 0
            ? 'Searching… · best passing: ' + bestLabel + ' concurrent lemmings'
            : 'Searching…';
          verdict.className = 'cap-verdict searching';
        }
      }

      const metaBits = [fmtInt(this.levels.length) + ' level' + (this.levels.length === 1 ? '' : 's') + ' probed'];
      if (this.terrains > 1) metaBits.push(fmtInt(this.terrains) + ' terrains');
      if (CFG.capacity_max > 0) {
        metaBits.push(this.terrains > 1
          ? 'ceiling ' + fmtInt(CFG.capacity_max) + ' × ' + fmtInt(this.terrains) + ' = ' + fmtInt(CFG.capacity_max * this.terrains)
          : 'ceiling ' + fmtInt(CFG.capacity_max));
      }
      if (this.done && this.best > 0 && (this.bestP95MS > 0 || this.bestRPS > 0)) {
        metaBits.push('p95 ' + fmtMs(this.bestP95MS));
        metaBits.push(this.bestRPS.toFixed(1) + ' req/s');
        metaBits.push((this.bestFail * 100).toFixed(2) + '% fail');
      }
      setText('cap-meta', metaBits.join(' · '));

      const body = $('cap-levels');
      if (body) {
        if (!this.levels.length) {
          const tr = el('tr');
          const td = el('td', 'muted', 'waiting for first capacity level…');
          td.colSpan = 6;
          tr.append(td);
          body.replaceChildren(tr);
        } else {
          const frag = document.createDocumentFragment();
          for (const lvl of this.levels) {
            const tr = el('tr', lvl.passed ? '' : 'cap-row-fail');
            const phase = String(lvl.phase || 'probe');
            const phaseCls = phase === 'confirm' ? 's2' : phase === 'narrowing' ? 's4' : 's3';
            const phaseTd = el('td');
            phaseTd.append(el('span', 'chip ' + phaseCls, phase));

            const failPct = (Number(lvl.failure_rate) || 0) * 100;
            const resTd = el('td');
            resTd.append(el('span', 'chip ' + (lvl.passed ? 's2' : 's5'), lvl.passed ? 'PASS' : 'FAIL'));

            const lvlTerrains = Number(lvl.terrains) || this.terrains;
            tr.append(
              phaseTd,
              el('td', 'num mono', fmtConcurrency(lvl.concurrency, Number(lvl.per_terrain) || 0, lvlTerrains)),
              el('td', 'num', fmtMs(Number(lvl.p95_ms) || 0)),
              el('td', 'num', (Number(lvl.rps) || 0).toFixed(1)),
              el('td', 'num' + (failPct > 0 ? ' bad' : ''), failPct.toFixed(2) + '%'),
              resTd
            );
            frag.append(tr);
          }
          body.replaceChildren(frag);
        }
      }

      this.drawChart();
    },

    chartPoints() {
      const byConc = new Map();
      for (const lvl of this.levels) {
        byConc.set(lvl.concurrency, lvl);
      }
      return [...byConc.values()].sort((a, b) => a.concurrency - b.concurrency);
    },

    drawChart() {
      const canvas = $('chart-capacity');
      if (!canvas || !this.active) return;
      const r = canvas.getBoundingClientRect();
      if (!r.width || !r.height) return;

      const dpr = Math.min(window.devicePixelRatio || 1, 2);
      canvas.width = Math.round(r.width * dpr);
      canvas.height = Math.round(r.height * dpr);
      const c = canvas.getContext('2d');
      c.setTransform(dpr, 0, 0, dpr, 0, 0);

      const W = r.width, H = r.height, L = 52, R = 48, T = 14, B = 24;
      const pw = W - L - R, ph = H - T - B;
      c.clearRect(0, 0, W, H);
      c.font = '11px ui-monospace, Menlo, monospace';

      const pts = this.chartPoints();
      this.points = pts;
      const budgetLeg = $('cap-budget-legend');
      const bestLeg = $('cap-best-legend');
      if (budgetLeg) budgetLeg.hidden = !(CFG.p95_gate > 0);
      if (bestLeg) bestLeg.hidden = !(this.done && this.best > 0);

      if (!pts.length) {
        c.fillStyle = P.muted;
        c.textAlign = 'center';
        c.fillText('probing initial concurrency level…', W / 2, H / 2);
        this.geom = null;
        return;
      }

      const nice = (v) => {
        if (v <= 0) return 1;
        const m = Math.pow(10, Math.floor(Math.log10(v / 4))), r2 = v / 4 / m;
        const step = (r2 <= 1 ? 1 : r2 <= 2 ? 2 : r2 <= 5 ? 5 : 10) * m;
        return Math.ceil(v / step) * step;
      };
      const budgetMS = CFG.p95_gate > 0 ? CFG.p95_gate * 1000 : 0;
      const maxP95 = nice(Math.max(1, budgetMS, ...pts.map((p) => Number(p.p95_ms) || 0)));
      const maxRPS = nice(Math.max(1, ...pts.map((p) => Number(p.rps) || 0)));
      const minC = pts[0].concurrency;
      const maxC = pts[pts.length - 1].concurrency;
      const X = (conc) => (minC === maxC ? L + pw / 2 : L + ((conc - minC) / (maxC - minC)) * pw);
      const Yp = (ms) => T + ph - (clamp(ms, 0, maxP95) / maxP95) * ph;
      const Yr = (rps) => T + ph - (clamp(rps, 0, maxRPS) / maxRPS) * ph;
      const fmtYms = (v) => (v >= 1000 ? (v / 1000).toFixed(1) + 's' : Math.round(v) + 'ms');

      c.strokeStyle = P.line;
      c.fillStyle = P.muted;
      c.lineWidth = 1;
      for (let i = 0; i <= 4; i++) {
        const vp = (maxP95 / 4) * i;
        const vr = (maxRPS / 4) * i;
        const y = Yp(vp);
        c.beginPath(); c.moveTo(L, y); c.lineTo(W - R, y); c.stroke();
        c.textAlign = 'right'; c.fillText(fmtYms(vp), L - 6, y + 4);
        c.textAlign = 'left'; c.fillText(vr >= 10 ? fmtInt(vr) : vr.toFixed(1), W - R + 6, y + 4);
      }

      c.textAlign = 'center';
      const labelStep = Math.max(1, Math.ceil(pts.length / 6));
      pts.forEach((p, i) => {
        if (i % labelStep === 0 || i === pts.length - 1) {
          c.fillText(fmtInt(p.concurrency), X(p.concurrency), H - 6);
        }
      });

      if (budgetMS > 0) {
        c.save();
        c.strokeStyle = P.red;
        c.setLineDash([4, 4]);
        c.lineWidth = 1.5;
        const by = Yp(budgetMS);
        c.beginPath(); c.moveTo(L, by); c.lineTo(W - R, by); c.stroke();
        c.restore();
      }

      if (this.done && this.best > 0 && this.best >= minC && this.best <= maxC) {
        c.save();
        c.strokeStyle = P.green;
        c.setLineDash([5, 4]);
        c.lineWidth = 1.5;
        const bx = X(this.best);
        c.beginPath(); c.moveTo(bx, T); c.lineTo(bx, T + ph); c.stroke();
        c.restore();
      }

      const drawSeries = (color, dotColor, getY) => {
        c.save();
        c.strokeStyle = color;
        c.lineWidth = 2;
        c.lineJoin = 'round';
        if (P.dark) { c.shadowColor = color; c.shadowBlur = 6; }
        if (pts.length > 1) {
          c.beginPath();
          pts.forEach((p, i) => {
            const x = X(p.concurrency), y = getY(p);
            if (i) c.lineTo(x, y); else c.moveTo(x, y);
          });
          c.stroke();
        }
        c.shadowBlur = 0;
        for (const p of pts) {
          const x = X(p.concurrency), y = getY(p);
          c.beginPath();
          c.arc(x, y, 4, 0, Math.PI * 2);
          c.fillStyle = p.passed ? dotColor : P.red;
          c.fill();
          c.strokeStyle = P.panel;
          c.lineWidth = 1.5;
          c.stroke();
        }
        c.restore();
      };

      drawSeries(P.yellow, P.green, (p) => Yr(Number(p.rps) || 0));
      drawSeries(P.pink, P.cyan, (p) => Yp(Number(p.p95_ms) || 0));

      if (this.hoverIdx != null && pts[this.hoverIdx]) {
        const p = pts[this.hoverIdx], x = X(p.concurrency);
        c.save();
        c.strokeStyle = P['line-strong'];
        c.setLineDash([3, 3]);
        c.beginPath(); c.moveTo(x, T); c.lineTo(x, T + ph); c.stroke();
        c.restore();
      }

      this.geom = { L, pw, minC, maxC, X };
    },

    hover(e) {
      if (!this.geom || !this.points.length) return;
      const canvas = $('chart-capacity');
      const r = canvas.getBoundingClientRect();
      const mx = e.clientX - r.left;
      let best = 0, bestDist = Infinity;
      this.points.forEach((p, i) => {
        const dist = Math.abs(this.geom.X(p.concurrency) - mx);
        if (dist < bestDist) { bestDist = dist; best = i; }
      });
      this.hoverIdx = best;
      this.drawChart();
      const p = this.points[best];
      if (!this.tip) this.tip = el('div', 'tip');
      const wrap = canvas.parentElement;
      if (this.tip.parentElement !== wrap) wrap.append(this.tip);
      const tipTerrains = Number(p.terrains) || this.terrains;
      this.tip.replaceChildren(
        el('b', null, fmtConcurrency(p.concurrency, Number(p.per_terrain) || 0, tipTerrains) + ' lemmings · ' + (p.phase || 'probe') + ' · ' + (p.passed ? 'PASS' : 'FAIL'))
      );
      const addRow = (color, text) => {
        const row = el('span');
        const sw = el('i');
        sw.style.background = color;
        row.append(sw, document.createTextNode(text));
        this.tip.append(row);
      };
      addRow(P.pink, 'p95: ' + fmtMs(Number(p.p95_ms) || 0));
      addRow(P.yellow, 'rps: ' + (Number(p.rps) || 0).toFixed(1) + ' / s');
      addRow(p.passed ? P.green : P.red, 'fail: ' + ((Number(p.failure_rate) || 0) * 100).toFixed(2) + '%');
      this.tip.style.left = (mx > r.width - 190 ? Math.max(8, mx - 180) : mx + 12) + 'px';
      this.tip.style.top = '8px';
    },

    leave() {
      this.hoverIdx = null;
      this.drawChart();
      if (this.tip) this.tip.remove();
    },
  };

  const capCanvas = $('chart-capacity');
  if (capCanvas) {
    capCanvas.addEventListener('pointermove', (e) => capacityUI.hover(e));
    capCanvas.addEventListener('pointerleave', () => capacityUI.leave());
  }

  function renderLoadBalancer(backends, jain, skew) {
    const sec = $('lb-section');
    const body = $('lb-body');
    if (!sec || !body) return;
    if (!backends || !backends.length) {
      sec.hidden = true;
      return;
    }
    sec.hidden = false;

    const metaBits = [fmtInt(backends.length) + ' backend' + (backends.length === 1 ? '' : 's')];
    if (CFG.target_strategy) metaBits.push(CFG.target_strategy);
    if (CFG.conn_mode) metaBits.push('conn ' + CFG.conn_mode);
    setText('lb-meta', metaBits.join(' · '));

    const fairEl = $('lb-fairness');
    if (fairEl) {
      const jf = Number(jain) || 0;
      fairEl.textContent = 'Jain ' + jf.toFixed(3);
      fairEl.className = 'metric-chip ' + (jf >= 0.95 ? 'good' : jf >= 0.8 ? 'warn' : 'bad');
    }
    const skewEl = $('lb-skew');
    if (skewEl) {
      const sk = Number(skew) || 0;
      skewEl.textContent = 'Max skew ' + sk.toFixed(1) + '%';
      skewEl.className = 'metric-chip ' + (sk <= 5 ? 'good' : sk <= 15 ? 'warn' : 'bad');
    }

    const frag = document.createDocumentFragment();
    for (const b of backends) {
      const tr = el('tr');
      const pct = clamp((Number(b.share) || 0) * 100, 0, 100);
      const barTd = el('td');
      const track = el('div', 'bar-track');
      const fill = el('div', 'bar-fill');
      fill.style.width = clamp(pct, 1, 100).toFixed(1) + '%';
      track.append(fill);
      barTd.append(track);

      tr.append(
        el('td', 'url', b.backend || '—'),
        el('td', 'num', fmtInt(b.hits)),
        el('td', 'num', pct.toFixed(1) + '%'),
        barTd,
        el('td', 'num' + (b.failed ? ' bad' : ''), fmtInt(b.failed)),
        el('td', 'num', fmtMs(Number(b.p95_ms) || 0))
      );
      frag.append(tr);
    }
    body.replaceChildren(frag);
  }

  function renderProtocolOps(operations, m) {
    const sec = $('proto-section');
    const body = $('proto-body');
    if (!sec || !body) return;
    const ops = operations || [];
    const key = activeProtoKey();
    const isNonHTTP = key !== 'http';
    const wsSent = Number(m && m.ws_frames_sent) || 0;
    const wsRecv = Number(m && m.ws_frames_recv) || 0;
    const sseEvts = Number(m && m.sse_events) || 0;

    if (!ops.length && !isNonHTTP && !wsSent && !wsRecv && !sseEvts) {
      sec.hidden = true;
      return;
    }
    sec.hidden = false;

    const metaBits = [PROTO_LABELS[key]];
    if (ops.length) metaBits.push(fmtInt(ops.length) + ' operation' + (ops.length === 1 ? '' : 's'));
    setText('proto-meta', metaBits.join(' · '));

    const wsBadge = $('ws-frames-badge');
    if (wsBadge) {
      if (wsSent > 0 || wsRecv > 0) {
        wsBadge.textContent = 'WS frames: ' + fmtInt(wsSent) + ' sent · ' + fmtInt(wsRecv) + ' recv';
        wsBadge.hidden = false;
      } else {
        wsBadge.hidden = true;
      }
    }
    const sseBadge = $('sse-events-badge');
    if (sseBadge) {
      if (sseEvts > 0) {
        sseBadge.textContent = 'SSE events: ' + fmtInt(sseEvts);
        sseBadge.hidden = false;
      } else {
        sseBadge.hidden = true;
      }
    }

    if (!ops.length) {
      const tr = el('tr');
      const td = el('td', 'muted', 'waiting for protocol operations…');
      td.colSpan = 4;
      tr.append(td);
      body.replaceChildren(tr);
      return;
    }

    const frag = document.createDocumentFragment();
    for (const op of ops) {
      const tr = el('tr');
      tr.append(
        el('td', 'url', op.operation || '—'),
        el('td', 'num', fmtInt(op.hits)),
        el('td', 'num' + (op.failed ? ' bad' : ''), fmtInt(op.failed)),
        el('td', 'num', fmtMs(Number(op.p95_ms) || 0))
      );
      frag.append(tr);
    }
    body.replaceChildren(frag);
  }

  function renderRate(rate, live, m) {
    const sec = $('rate-section');
    const dispatchBody = $('rate-dispatch-body');
    const latBody = $('rate-latency-body');
    const pill = $('rate-pill');
    if (!sec || !dispatchBody || !latBody) return;
    const active = !!rate || CFG.rate_rps > 0;
    if (pill) pill.hidden = !active;
    if (!active) {
      sec.hidden = true;
      return;
    }
    sec.hidden = false;

    const r = rate || {
      target_rps: CFG.rate_rps || 0,
      end_rps: CFG.rate_end_rps || 0,
      achieved_rps: 0,
      scheduled: (m && m.rate_scheduled) || 0,
      completed: (m && m.rate_completed) || 0,
      dropped: (m && m.rate_dropped) || 0,
      max_workers: CFG.rate_max_workers || 0,
      peak_workers: (m && m.rate_peak_workers) || 0,
      corrected_p50_ns: 0,
      corrected_p95_ns: 0,
      corrected_p99_ns: 0,
      max_queue_delay_ns: 0,
    };
    const activeWorkers = Number(m && m.rate_active_workers) || 0;
    const targetVal = Number(r.target_rps) || 0;
    const endVal = Number(r.end_rps) || 0;
    const achievedVal = Number(r.achieved_rps) || 0;
    const droppedVal = Number(r.dropped) || 0;

    const targetStr = endVal > 0 && endVal !== targetVal
      ? targetVal.toFixed(1) + ' → ' + endVal.toFixed(1) + '/s'
      : targetVal.toFixed(1) + '/s';
    setText('rate-meta', endVal > 0 && endVal !== targetVal ? 'linear arrival ramp' : 'constant open-model arrival pace');

    const tChip = $('rate-target-chip');
    if (tChip) { tChip.textContent = 'Target ' + targetStr; tChip.className = 'metric-chip'; }
    const aChip = $('rate-achieved-chip');
    if (aChip) {
      aChip.textContent = 'Achieved ' + achievedVal.toFixed(1) + '/s';
      aChip.className = 'metric-chip ' + (achievedVal > 0 && targetVal > 0 && achievedVal < targetVal * 0.85 ? 'warn' : 'good');
    }
    const dChip = $('rate-dropped-chip');
    if (dChip) {
      dChip.textContent = 'Dropped ' + fmtInt(droppedVal);
      dChip.className = 'metric-chip ' + (droppedVal > 0 ? 'bad' : 'good');
    }
    const wChip = $('rate-workers-chip');
    if (wChip) {
      const maxW = Number(r.max_workers) || 0;
      const peakW = Number(r.peak_workers) || 0;
      wChip.textContent = 'Workers ' + fmtInt(activeWorkers) + ' active · peak ' + fmtInt(peakW) + (maxW ? ' / ' + fmtInt(maxW) : '');
      wChip.className = 'metric-chip ' + (maxW > 0 && peakW >= maxW ? 'warn' : '');
    }

    const dFrag = document.createDocumentFragment();
    [
      ['Scheduled dispatches', fmtInt(r.scheduled), false],
      ['Completed dispatches', fmtInt(r.completed), false],
      ['Dropped dispatches', fmtInt(droppedVal), droppedVal > 0],
      ['Peak / max workers', fmtInt(r.peak_workers) + (r.max_workers ? ' / ' + fmtInt(r.max_workers) : ''), false],
      ['Max queue delay', fmtNs(r.max_queue_delay_ns), (Number(r.max_queue_delay_ns) || 0) > 0],
    ].forEach(([label, val, warn]) => {
      const tr = el('tr');
      tr.append(el('td', null, label), el('td', 'num mono' + (warn ? ' bad' : ''), val));
      dFrag.append(tr);
    });
    dispatchBody.replaceChildren(dFrag);

    const lFrag = document.createDocumentFragment();
    const rawP50 = live ? live.p50_ns : 0;
    const rawP95 = live ? live.p95_ns : 0;
    const rawP99 = live ? live.p99_ns : 0;
    [
      ['p50', rawP50, r.corrected_p50_ns],
      ['p95', rawP95, r.corrected_p95_ns],
      ['p99', rawP99, r.corrected_p99_ns],
    ].forEach(([pctLabel, rawNs, corrNs]) => {
      const tr = el('tr');
      const inflated = (Number(corrNs) || 0) > (Number(rawNs) || 0) * 1.25 && (Number(corrNs) || 0) > 0;
      tr.append(
        el('td', 'mono', pctLabel),
        el('td', 'num mono', rawNs ? fmtNs(rawNs) : '—'),
        el('td', 'num mono' + (inflated ? ' bad' : ''), corrNs ? fmtNs(corrNs) : '—')
      );
      lFrag.append(tr);
    });
    latBody.replaceChildren(lFrag);
  }

  function renderTLS(tls) {
    const sec = $('tls-section');
    const certBody = $('tls-cert-body');
    const negBody = $('tls-neg-body');
    const mtlsPill = $('mtls-pill');
    if (!sec || !certBody || !negBody) return;
    if (!tls) {
      sec.hidden = true;
      if (mtlsPill) mtlsPill.hidden = !CFG.mutual_tls;
      return;
    }
    sec.hidden = false;
    if (mtlsPill) mtlsPill.hidden = !(tls.mutual_tls || CFG.mutual_tls);

    const hs = Number(tls.handshakes) || 0;
    const errs = Number(tls.handshake_errors) || 0;
    setText('tls-meta', fmtInt(hs) + ' handshake' + (hs === 1 ? '' : 's') + (errs > 0 ? ' · ' + fmtInt(errs) + ' error' + (errs === 1 ? '' : 's') : ''));

    const minChip = $('tls-min-chip');
    if (minChip) {
      minChip.textContent = 'Min ' + (tls.min_version_configured || 'TLS 1.2');
      minChip.className = 'metric-chip good';
    }
    const mtlsChip = $('tls-mtls-chip');
    if (mtlsChip) mtlsChip.hidden = !tls.mutual_tls;

    const errChip = $('tls-err-chip');
    if (errChip) {
      errChip.textContent = 'Errors ' + fmtInt(errs);
      errChip.className = 'metric-chip ' + (errs > 0 ? 'bad' : 'good');
    }

    const expChip = $('tls-expiry-chip');
    const hasNotAfter = !!(tls.cert_not_after && !String(tls.cert_not_after).startsWith('0001-01-01'));
    if (expChip) {
      if (hasNotAfter) {
        const days = Number(tls.cert_days_left) || 0;
        expChip.textContent = (tls.expiry_warning ? '⚠ ' : '') + 'Cert ' + fmtInt(days) + 'd left';
        expChip.className = 'metric-chip ' + (days < 0 ? 'bad' : tls.expiry_warning ? 'warn' : 'good');
        expChip.hidden = false;
      } else {
        expChip.hidden = true;
      }
    }

    const cFrag = document.createDocumentFragment();
    const certRows = [
      ['Min TLS configured', tls.min_version_configured || 'TLS 1.2', false],
      ['Mutual TLS (mTLS)', tls.mutual_tls ? 'enabled' : 'disabled', false],
      ['Handshakes', fmtInt(hs), false],
      ['Handshake errors', fmtInt(errs), errs > 0],
    ];
    if (tls.cert_subject) certRows.push(['Cert subject', tls.cert_subject, false]);
    if (tls.cert_issuer) certRows.push(['Cert issuer', tls.cert_issuer, false]);
    if (hasNotAfter) {
      const days = Number(tls.cert_days_left) || 0;
      const expText = String(tls.cert_not_after).replace('T', ' ').replace('Z', ' UTC') +
        ' (' + fmtInt(days) + 'd left' + (tls.expiry_warning ? ' · <30d warning' : '') + ')';
      certRows.push(['Cert expires', expText, !!tls.expiry_warning]);
    }
    certRows.forEach(([k, v, warn]) => {
      const tr = el('tr');
      tr.append(el('td', null, k), el('td', 'mono' + (warn ? ' bad' : ''), String(v)));
      cFrag.append(tr);
    });
    certBody.replaceChildren(cFrag);

    const nFrag = document.createDocumentFragment();
    const addRows = (kind, chipCls, rows) => {
      for (const row of rows || []) {
        const tr = el('tr');
        const kindTd = el('td');
        kindTd.append(el('span', 'chip ' + chipCls, kind));
        tr.append(
          kindTd,
          el('td', 'url', row.label || '—'),
          el('td', 'num', fmtInt(row.count)),
          el('td', 'num', ((Number(row.share) || 0) * 100).toFixed(1) + '%')
        );
        nFrag.append(tr);
      }
    };
    addRows('ver', 's2', tls.versions);
    addRows('cipher', 's3', tls.ciphers);
    addRows('alpn', 's0', tls.alpns);
    if (!nFrag.childNodes.length) {
      const tr = el('tr');
      const td = el('td', 'muted', 'no completed TLS handshakes yet');
      td.colSpan = 4;
      tr.append(td);
      nFrag.append(tr);
    }
    negBody.replaceChildren(nFrag);
  }

  // ── the feed ─────────────────────────────────────────────────────────────
  const GLYPH = { fail: '✗', capture: '◉', queue: '⧗', admit: '→', home: '✓', terrain: '▦', swarm: '★', drop: '!', unborn: '∅', capacity: '⚡' };
  function feedLine(item) {
    const li = el('li', item.k);
    if (item.artifact_id) li.dataset.artifactId = item.artifact_id;
    else if (item.id) li.dataset.id = item.id;
    li.append(el('span', 't', fmtClock(item.t)), el('span', 'g', GLYPH[item.k] || '·'));
    const text = el('span');
    const who = () => el('b', null, (item.num ? '#' + item.num + ' ' : '') + (item.n || 'a lemming'));
    switch (item.k) {
      case 'fail':
        text.append(who(), ' hit ', el('code', null, item.p || '/'), ' — ' + (item.st || 'no response') + (item.x ? ' · ' + item.x : '') + ' · ' + fmtMs(item.ms));
        break;
      case 'capture':
        text.append('captured artifact for ', who(), ' on ', el('code', null, item.p || '/'), ' (' + (item.x || 'error') + ')');
        break;
      case 'queue': text.append(who(), ' queued at #' + (item.x || '?') + ' for ', el('code', null, item.p || '/')); break;
      case 'admit': text.append(who(), ' admitted after ' + fmtMs(item.ms)); break;
      case 'home': text.append(who(), ' went home safe after ' + (item.x || '?') + ' pages'); break;
      case 'terrain': text.append('terrain ' + item.tr + ' is ' + item.x); break;
      case 'unborn': text.append('a lemming in terrain ' + item.tr + ' never started' + (item.x ? ': ' + item.x : '')); break;
      default: text.append(item.x || item.k);
    }
    li.append(text);
    return li;
  }
  function addFeed(items) {
    const list = $('feed');
    for (const item of items) {
      if (item.seq && item.seq <= state.lastFeedSeq) continue;
      if (item.seq) state.lastFeedSeq = item.seq;
      list.prepend(feedLine(item));
    }
    while (list.children.length > 80) list.lastChild.remove();
  }
  $('feed').addEventListener('click', (e) => {
    const artLi = e.target.closest('li[data-artifact-id]');
    if (artLi) { forensicsUI.open(artLi.dataset.artifactId); return; }
    const li = e.target.closest('li[data-id]');
    if (li) inspector.follow(li.dataset.id);
  });

  // ── stats & phase ────────────────────────────────────────────────────────
  function setPhase(phase) {
    if (!phase || phase === state.phase) return;
    state.phase = phase;
    const e = $('phase');
    e.dataset.phase = phase; e.textContent = phase;
    $('review-bar').hidden = phase !== 'reviewing';
    if (phase === 'done') showFinale();
  }

  function applyStats(s) {
    state.stats = s;
    const m = s.m, live = s.live;
    setPhase(s.phase);
    setText('elapsed', fmtClock(m.elapsed_secs));
    setText('eta', CFG.eta ? 'of ~' + fmtClock(CFG.eta) : '');
    setText('alive', fmtInt(m.alive));
    setText('alive-sub', CFG.total ? fmtInt(m.lemmings_started || m.completed) + ' of ' + fmtInt(CFG.total) + ' started' : '');
    setText('completed', fmtInt(m.completed));
    setText('started', fmtInt(m.lemmings_started));
    setText('failed', fmtInt(m.failed));
    setText('visits', fmtInt(m.total_visits));
    setText('bytes', m.total_bytes);
    setText('terrains', fmtInt(m.terrains_online) + ' terrain' + (m.terrains_online === 1 ? '' : 's') + ' online');
    ['XX2', 'XX3', 'XX4', 'XX5'].forEach((k) => setText(k, fmtInt(m[k])));
    setText('wr', fmtInt(m.waiting_room));
    document.title = (m.alive ? fmtInt(m.alive) + ' alive · ' : '') + 'lemmings — ' + host;
    setText('scene-count', scene.slots.size + ' on the terrain' + (m.alive > scene.slots.size ? ' of ' + fmtInt(m.alive) + ' alive' : ''));

    const assetReqs = m.asset_requests || 0;
    const assetFail = m.asset_failed || 0;
    const asset403 = m.asset_denied_403 || 0;
    const assetBytes = m.asset_bytes || 0;
    if (assetReqs > 0 || CFG.assets) {
      setText('assets-count', fmtInt(assetReqs));
      const abits = [fmtBytes(assetBytes)];
      if (live && live.assets && live.assets.p95_ns > 0) abits.push('p95 ' + fmtNs(live.assets.p95_ns));
      if (asset403 > 0) abits.push(fmtInt(asset403) + ' 403');
      if (assetFail > 0) abits.push(fmtInt(assetFail) + ' fail');
      setText('assets-sub', abits.join(' · '));
      $('assets-kpi').className = 'kpi ' + (asset403 > 0 ? 'red' : assetFail > 0 ? 'yellow' : assetReqs > 0 ? 'cyan' : '');
    } else {
      setText('assets-count', '—');
      setText('assets-sub', 'off (-assets)');
      $('assets-kpi').className = 'kpi';
    }

    const bans429 = m.bans_429 || 0;
    const bans403 = m.bans_403 || 0;
    const bansTotal = bans429 + bans403;
    const admitPasses = (live && live.concert && live.concert.admit_passes) || 0;
    setText('bans-count', fmtInt(bansTotal));
    const bbits = [fmtInt(bans429) + ' 429', fmtInt(bans403) + ' 403'];
    if (admitPasses > 0) bbits.push(fmtInt(admitPasses) + ' passes');
    setText('bans-sub', bbits.join(' · '));
    $('bans-kpi').className = 'kpi ' + (bansTotal > 0 ? 'red' : admitPasses > 0 ? 'green' : '');

    const scoutVisits = m.scout_visits || 0;
    const scoutFail = m.scout_failures || 0;
    const scoutsAlive = m.scouts_alive || 0;
    if (CFG.scouts > 0 || scoutVisits > 0 || scoutsAlive > 0) {
      setText('scouts-count', fmtInt(scoutVisits));
      setText('scouts-sub', fmtInt(scoutsAlive) + ' alive · ' + fmtInt(scoutFail) + ' fail');
      $('scouts-kpi').className = 'kpi ' + (scoutFail > 0 ? 'yellow' : 'cyan');
    } else {
      setText('scouts-count', '0');
      setText('scouts-sub', 'off (-scouts)');
      $('scouts-kpi').className = 'kpi';
    }

    const prev = state.lastVisits;
    state.lastVisits = m.total_visits;
    if (prev !== undefined) setText('rate', fmtInt(m.total_visits - prev) + ' / s');

    if (s.forensics) forensicsUI.applyStats(s.forensics);

    const polls = m.queue_polls || 0;
    if (live) {
      const rate = live.failure_rate * 100;
      setText('failrate', rate.toFixed(rate < 10 ? 2 : 1) + '%');
      setText('failed-visits', fmtInt(live.failed) + ' visits' + (live.cancelled ? ' · ' + fmtInt(live.cancelled) + ' cut' : ''));
      $('failrate-kpi').className = 'kpi ' + (live.failed ? (CFG.fail_gate >= 0 && live.failure_rate > CFG.fail_gate ? 'red' : 'yellow') : 'green');
      setText('p95', fmtNs(live.p95_ns));
      setText('p50', 'p50 ' + fmtNs(live.p50_ns) + ' · p99 ' + fmtNs(live.p99_ns));
      setText('rescued', live.sessions ? live.rescued_percent.toFixed(1) + '%' : '—');
      setText('rescued-sub', live.sessions ? fmtInt(live.rescued) + ' of ' + fmtInt(live.sessions) + ' flawless' : 'flawless lives');
      const rm = live.room || {};
      const totalPolls = Math.max(polls, rm.total_polls || 0);
      if (rm.held || totalPolls) {
        const wbits = [];
        if (rm.admitted) wbits.push(fmtInt(rm.admitted) + ' admitted');
        if (totalPolls) wbits.push(fmtInt(totalPolls) + ' polls');
        if (rm.p95_wait_ns) wbits.push('p95 ' + fmtNs(rm.p95_wait_ns));
        if (rm.died_in_line) wbits.push(fmtInt(rm.died_in_line) + ' gave up');
        if (rm.expired) wbits.push(fmtInt(rm.expired) + ' exp');
        if (rm.denied) wbits.push(fmtInt(rm.denied) + ' denied');
        setText('wr-sub', wbits.join(' · ') || 'queued');
      } else {
        setText('wr-sub', 'never queued');
      }
      charts.update(live);
      renderPlan(live.plan || null);
      renderPaths(live.paths || []);
      renderCauses(live.causes || []);
    } else {
      renderPlan(null);
      if (polls > 0) setText('wr-sub', fmtInt(polls) + ' polls');
    }
    if (s.capacity) capacityUI.applySnapshot(s.capacity);

    const backends = (s.backends && s.backends.length) ? s.backends : ((live && live.backends) || []);
    const operations = (s.operations && s.operations.length) ? s.operations : ((live && live.operations) || []);
    const jain = (s.jain_fairness !== undefined && s.jain_fairness !== 0) ? s.jain_fairness : ((live && live.jain_fairness) || 0);
    const skew = (s.backend_skew !== undefined && s.backend_skew !== 0) ? s.backend_skew : ((live && live.backend_skew) || 0);
    renderRate(s.rate || (live && live.rate) || null, live, m);
    renderTLS(s.tls || (live && live.tls) || null);
    renderLoadBalancer(backends, jain, skew);
    renderProtocolOps(operations, m);

    renderTerrains(s.terrains || []);
    const droppedQueue = (s.forensics && s.forensics.dropped_queue) || 0;
    if (m.dropped_logs > 0 || droppedQueue > 0) {
      const dbits = [];
      if (m.dropped_logs > 0) dbits.push(fmtInt(m.dropped_logs) + ' life records');
      if (droppedQueue > 0) dbits.push(fmtInt(droppedQueue) + ' forensic captures');
      showBanner('⚠ DATA DROPPED: ' + dbits.join(' and ') + ' were dropped under backpressure. Aggregate visit totals remain exact.', false);
    }
  }

  function renderPlan(plan) {
    const sec = $('plan-section');
    const body = $('plan-body');
    if (!sec || !body) return;
    if (!plan) {
      sec.hidden = true;
      return;
    }
    sec.hidden = false;
    const metaBits = [
      'plan cohort: ' + fmtInt(plan.plan_passed) + ' / ' + fmtInt(plan.plan_lemmings) + ' passed (' +
        (plan.plan_lemmings ? Number(plan.plan_pass_rate || 0).toFixed(1) + '%' : '—') + ')',
    ];
    if (plan.plan_failed > 0) metaBits.push(fmtInt(plan.plan_failed) + ' failed');
    if (plan.rogue_lemmings > 0 || plan.rogue_rate > 0) {
      metaBits.push('rogue: ' + fmtInt(plan.rogue_lemmings) + ' (' + fmtInt(plan.rogue_flawless) + ' flawless · ' + (Number(plan.rogue_rate || 0) * 100).toFixed(1) + '%)');
    }
    setText('plan-meta', metaBits.join(' · '));

    const personas = plan.personas || [];
    if (!personas.length) {
      body.replaceChildren(el('p', 'muted', 'Waiting for plan execution telemetry…'));
      return;
    }
    const frag = document.createDocumentFragment();
    for (const persona of personas) {
      const block = el('div', 'plan-persona');
      const head = el('div', 'plan-persona-head');
      head.append(el('span', 'plan-persona-name', persona.name));
      const pBits = [
        'weight ' + fmtInt(persona.weight || 1),
        fmtInt(persona.passed) + ' / ' + fmtInt(persona.lemmings) + ' passed (' + (persona.lemmings ? Number(persona.pass_rate || 0).toFixed(1) + '%' : '—') + ')',
        fmtInt(persona.total_steps || (persona.steps ? persona.steps.length : 0)) + ' steps',
      ];
      head.append(el('span', 'plan-persona-meta', pBits.join(' · ')));
      block.append(head);

      const wrap = el('div', 'plan-table-wrap');
      const tbl = el('table', 'plan-table');
      const thead = el('thead');
      const htr = el('tr');
      [
        ['#', 'num'], ['step', ''], ['method', ''], ['path', ''],
        ['hits', 'num'], ['passed', 'num'], ['failed', 'num'],
        ['p50', 'num'], ['p95', 'num'], ['top failure', ''],
      ].forEach(([label, cls]) => htr.append(el('th', cls || null, label)));
      thead.append(htr);
      tbl.append(thead);

      const tbody = el('tbody');
      const steps = persona.steps || [];
      if (!steps.length) {
        const tr = el('tr');
        const td = el('td', 'muted', 'No steps recorded yet.');
        td.colSpan = 10;
        tr.append(td);
        tbody.append(tr);
      } else {
        for (const st of steps) {
          const tr = el('tr');
          const m = String(st.method || 'GET').toUpperCase();
          const mTd = el('td');
          mTd.append(el('span', 'method-badge ' + methodClass(m), m));
          tr.append(
            el('td', 'num muted', String(st.index)),
            el('td', 'step-name', st.name || '—'),
            mTd,
            el('td', 'url', st.path || '/'),
            el('td', 'num', fmtInt(st.hits)),
            el('td', 'num' + (st.passed ? ' good' : ''), fmtInt(st.passed)),
            el('td', 'num' + (st.failed ? ' bad' : ''), fmtInt(st.failed)),
            el('td', 'num', st.hits ? fmtNs(st.p50_ns) : '—'),
            el('td', 'num', st.hits ? fmtNs(st.p95_ns) : '—'),
            el('td', st.top_failure ? 'step-fail mono' : 'muted', st.top_failure || '—')
          );
          tbody.append(tr);
        }
      }
      tbl.append(tbody);
      wrap.append(tbl);
      block.append(wrap);
      frag.append(block);
    }
    body.replaceChildren(frag);
  }

  function renderPaths(paths) {
    const body = $('paths');
    if (!paths.length) return;
    body.replaceChildren(...paths.map((p) => {
      const tr = el('tr');
      const url = el('td', 'url'); url.append(document.createTextNode(p.url));
      const bar = el('div', 'bar'); bar.style.width = clamp(p.hit_share * 100, 1, 100) + '%'; url.append(bar);
      tr.append(url, el('td', 'num', fmtInt(p.hits)), el('td', 'num', fmtNs(p.p50_ns)), el('td', 'num', fmtNs(p.p95_ns)),
        el('td', 'num' + (p.failed ? ' bad' : ''), fmtInt(p.failed)));
      return tr;
    }));
  }

  function renderCauses(causes) {
    const list = $('causes');
    if (!causes.length) {
      const li = el('li'); li.append(el('span', 'none', 'nothing — every visit passed'));
      list.replaceChildren(li); return;
    }
    list.replaceChildren(...causes.slice(0, 8).map((c) => {
      const li = el('li');
      li.append(el('code', null, c.label), el('span', null, fmtInt(c.count)));
      const bar = el('span', 'bar'); bar.style.width = clamp(c.share * 100, 2, 100) + '%';
      li.append(bar); return li;
    }));
  }

  function renderTerrains(tiles) {
    const map = $('terrain-map');
    if (!tiles.length) return;
    if (map.children.length !== tiles.length) {
      map.replaceChildren(...tiles.map(() => el('div', 'tile')));
      setText('map-note', tiles.length < CFG.terrain ? fmtInt(CFG.terrain) + ' terrains in ' + tiles.length + ' tiles' : fmtInt(CFG.terrain) + ' terrains');
    }
    const perTile = Math.max(1, (CFG.pack || 1) * (CFG.terrain || 1) / tiles.length);
    tiles.forEach((t, i) => {
      const d = map.children[i];
      const cls = 'tile' + (t.s === 1 ? ' on' : t.s === 2 ? ' done' : '') + (t.f ? ' hurt' : '');
      if (d.className !== cls) d.className = cls;
      d.style.setProperty('--heat', clamp(t.a / perTile, 0.08, 1).toFixed(2));
      d.style.setProperty('--pain', clamp(t.v ? t.f / t.v * 5 : 0, 0.1, 1).toFixed(2));
      d.title = (t.from === t.to ? 'terrain ' + t.from : 'terrains ' + t.from + '–' + t.to) + ' · ' +
        ['waiting', 'online', 'done'][t.s] + ' · ' + fmtInt(t.a) + ' alive · ' + fmtInt(t.v) + ' visits · ' + fmtInt(t.f) + ' failed';
    });
  }

  function showBanner(text, bad) {
    const b = $('banner');
    b.textContent = text; b.className = 'banner' + (bad ? ' bad' : ''); b.hidden = false;
  }
  const hideBanner = () => { $('banner').hidden = true; };

  function showFinale() {
    if (state.finaleShown) return;
    state.finaleShown = true;
    setTimeout(() => {
      const live = state.stats && state.stats.live;
      if (!live) return;
      const pct = live.sessions ? live.rescued_percent : 0;
      const score = $('finale-score');
      score.textContent = pct.toFixed(1) + '%';
      score.className = 'score ' + (pct >= 99.95 ? 'good' : pct >= 50 ? 'meh' : 'bad');
      setText('finale-title', !live.sessions ? 'No lemmings made it home to report.'
        : live.rescued === live.sessions ? 'All lemmings accounted for.'
          : pct >= 90 ? 'So close. A few lemmings hit trouble.' : pct >= 50 ? 'Oh no! Many lemmings hit trouble.' : 'Oh no! Most lemmings hit trouble.');
      setText('finale-caption', 'rescued — ' + fmtInt(live.rescued) + ' of ' + fmtInt(live.sessions) + ' lived without a failed page');
      setText('finale-visits', fmtInt(live.visits));
      setText('finale-failed', (live.failure_rate * 100).toFixed(2) + '%');
      setText('finale-p95', fmtNs(live.p95_ns));
      const gates = $('finale-gates');
      gates.replaceChildren();
      if (CFG.fail_gate >= 0) {
        const ok = live.failure_rate <= CFG.fail_gate;
        gates.append(el('span', 'gate ' + (ok ? 'pass' : 'fail'), (ok ? '✓' : '✗') + ' failure rate ≤ ' + (CFG.fail_gate * 100).toFixed(2) + '%'));
      }
      if (CFG.p95_gate > 0) {
        const ok = live.p95_ns / 1e9 <= CFG.p95_gate;
        gates.append(el('span', 'gate ' + (ok ? 'pass' : 'fail'), (ok ? '✓' : '✗') + ' p95 ≤ ' + fmtMs(CFG.p95_gate * 1000)));
      }
      if (CFG.min_plan_pass_gate >= 0 && live.plan) {
        const obsShare = live.plan.plan_lemmings > 0 ? live.plan.plan_passed / live.plan.plan_lemmings : 0;
        const ok = live.plan.plan_lemmings > 0 && obsShare >= CFG.min_plan_pass_gate;
        gates.append(el('span', 'gate ' + (ok ? 'pass' : 'fail'),
          (ok ? '✓' : '✗') + ' plan pass rate ' + (obsShare * 100).toFixed(2) + '% ≥ ' + (CFG.min_plan_pass_gate * 100).toFixed(2) + '%'));
      }
      $('finale').hidden = false;
      $('finale').querySelector('button').focus();
    }, 900);
  }

  function applyFrame(f) {
    state.serverT = f.t; state.tAt = performance.now();
    setPhase(f.phase);
    for (const ev of f.ev || []) scene.apply(ev);
    if (f.stage) scene.reconcile(f.stage);
    if (f.feed && f.feed.length) addFeed(f.feed);
  }

  // ── SSE connection ───────────────────────────────────────────────────────
  let source = null, failures = 0;
  function connect() {
    source = new EventSource('/events');
    source.onopen = () => { failures = 0; if (state.phase !== 'done') hideBanner(); };
    source.onmessage = (e) => {
      let msg;
      try { msg = JSON.parse(e.data); } catch (err) { return; }
      if (msg.kind === 'frame') applyFrame(msg.data);
      else if (msg.kind === 'metrics') applyStats(msg.data);
      else if (msg.kind === 'artifact') forensicsUI.onArtifact(msg.data);
      else if (msg.kind === 'artifact_review') forensicsUI.onReviewUpdate(msg.data);
      else if (msg.kind === 'capacity_level') capacityUI.onLevel(msg.data);
      else if (msg.kind === 'capacity_done') capacityUI.onDone(msg.data);
    };
    source.onerror = async () => {
      failures++;
      if (state.phase === 'done') {
        source.close();
        showBanner('The run is over. This page is frozen at its final moment — the report is on disk.', false);
        return;
      }
      showBanner('Connection lost — reconnecting…', false);
      try {
        const r = await fetch('/metrics', { cache: 'no-store' });
        if (r.status === 401) location.reload();
      } catch (err) {
        if (failures >= 3) {
          source.close();
          showBanner('The lemmings process has exited. This page shows the last moment it saw.', true);
        }
      }
    };
  }

  async function coldStart() {
    try {
      const r = await fetch('/api/state', { cache: 'no-store' });
      if (r.status === 401) { location.reload(); return; }
      const s = await r.json();
      state.serverT = s.t; state.tAt = performance.now();
      setPhase(s.phase);
      scene.reconcile(s.stage || []);
      addFeed(s.feed || []);
      applyStats(s.stats);
      const initCap = s.capacity || (s.stats && s.stats.capacity);
      if (initCap) capacityUI.applySnapshot(initCap);
      forensicsUI.loadInitial(s.artifacts || [], s.forensics);
      if (!(s.feed || []).length) {
        const rr = await fetch('/replay', { cache: 'no-store' });
        if (rr.ok) {
          const replay = await rr.json();
          addFeed((replay.events || []).filter((e) => e.kind === 'terrain.online' || e.kind === 'visit.error').slice(-20)
            .map((e) => (e.kind === 'visit.error'
              ? { k: 'fail', t: 0, id: e.lemming_id, num: e.lemming_number, tr: e.terrain, st: e.status_code, p: (() => { try { return new URL(e.url).pathname; } catch (x) { return e.url; } })(), ms: (e.duration_ns || 0) / 1e6 }
              : { k: 'terrain', t: 0, tr: e.terrain, x: 'online' })));
        }
      }
    } catch (e) {}
  }

  // ── UI event wiring ──────────────────────────────────────────────────────
  document.addEventListener('click', async (e) => {
    const openArt = e.target.closest('[data-open-artifact]');
    if (openArt) { forensicsUI.open(openArt.dataset.openArtifact); return; }

    const filterStatus = e.target.closest('[data-filter-status]');
    if (filterStatus) {
      forensicsUI.filterStatus = filterStatus.dataset.filterStatus;
      $('status-filters').querySelectorAll('.pill-btn').forEach((b) => b.classList.toggle('active', b === filterStatus));
      forensicsUI.renderGrid();
      return;
    }

    const filterKind = e.target.closest('[data-filter-kind]');
    if (filterKind) {
      forensicsUI.filterKind = filterKind.dataset.filterKind;
      $('kind-filters').querySelectorAll('.pill-btn').forEach((b) => b.classList.toggle('active', b === filterKind));
      forensicsUI.renderGrid();
      return;
    }

    const tab = e.target.closest('[data-tab]');
    if (tab) { forensicsUI.setTab(tab.dataset.tab); return; }

    const triage = e.target.closest('[data-triage]');
    if (triage) {
      forensicsUI.selectedTriage = triage.dataset.triage;
      $('triage-buttons').querySelectorAll('[data-triage]').forEach((b) => b.classList.toggle('active', b === triage));
      forensicsUI.saveTriage();
      return;
    }

    const action = e.target.closest('[data-action]');
    if (!action) return;
    switch (action.dataset.action) {
      case 'follow-random': inspector.followRandom(); break;
      case 'release': inspector.release(); break;
      case 'close-finale': $('finale').hidden = true; break;
      case 'close-modal': forensicsUI.close(); break;
      case 'prev-artifact': forensicsUI.step(-1); break;
      case 'next-artifact': forensicsUI.step(1); break;
      case 'save-triage': forensicsUI.saveTriage(); break;
      case 'finalize-run': {
        const btn = $('finalize-btn');
        btn.disabled = true; btn.textContent = 'finalizing reports…';
        try {
          await fetch('/api/finalize', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}' });
        } catch (err) {}
        break;
      }
    }
  });

  $('artifact-search').addEventListener('input', (e) => {
    forensicsUI.query = e.target.value;
    forensicsUI.renderGrid();
  });

  $('triage-note').addEventListener('keydown', (e) => {
    if (e.key === 'Enter') {
      e.preventDefault();
      forensicsUI.saveTriage();
    }
  });
  $('triage-note').addEventListener('change', () => {
    forensicsUI.saveTriage();
  });

  $('artifact-modal').addEventListener('click', (e) => {
    if (e.target === $('artifact-modal')) forensicsUI.close();
  });

  document.addEventListener('keydown', (e) => {
    if (e.target.matches('input, textarea') || e.metaKey || e.ctrlKey || e.altKey) return;
    if (!$('artifact-modal').hidden) {
      if (e.key === 'Escape') forensicsUI.close();
      else if (e.key === 'ArrowLeft') forensicsUI.step(-1);
      else if (e.key === 'ArrowRight') forensicsUI.step(1);
      return;
    }
    if (e.key === 'f') inspector.followRandom();
    else if (e.key === 't') toggleTheme();
    else if (e.key === 'x') toggleFx();
    else if (e.key === 'Escape') { if (!$('finale').hidden) $('finale').hidden = true; else inspector.release(); }
  });

  window.matchMedia('(prefers-color-scheme: light)').addEventListener('change', (e) => {
    let saved = null;
    try { saved = localStorage.getItem('lemmings-theme'); } catch (err) {}
    if (saved) return;
    root.dataset.theme = e.matches ? 'light' : 'dark';
    readPalette(); scene.paintBackground(); charts.redraw(); capacityUI.drawChart();
  });
  window.addEventListener('resize', () => { charts.redraw(); capacityUI.drawChart(); });

  const planLabel = (CFG.plans && CFG.plans.length)
    ? (CFG.plans.length === 1 ? 'plan “' + CFG.plans[0] + '”' : CFG.plans.length + ' plans (' + CFG.plans.join(', ') + ')') +
      (CFG.rogue_rate > 0 ? ' · ' + (CFG.rogue_rate * 100).toFixed(1) + '% rogue' : '')
    : (CFG.navigation || 'links') + ' navigation';
  setText('plan', fmtInt(CFG.terrain) + ' × ' + fmtInt(CFG.pack) + ' lemmings · ' +
    (activeProtoKey() !== 'http' ? PROTO_LABELS[activeProtoKey()] + ' · ' : '') +
    (CFG.capacity_mode ? 'capacity mode · ' : '') +
    (CFG.rate_rps > 0 ? 'rate ' + Number(CFG.rate_rps).toFixed(1) + (CFG.rate_end_rps > 0 && CFG.rate_end_rps !== CFG.rate_rps ? '→' + Number(CFG.rate_end_rps).toFixed(1) : '') + '/s · ' : '') +
    (CFG.mutual_tls ? 'mTLS · ' : '') +
    planLabel + ' · ramp ' +
    (CFG.ramp_shape || 'linear') +
    (CFG.assets ? ' · assets (' + (CFG.assets_per_page || 8) + '/page)' : '') +
    (CFG.scouts ? ' · ' + CFG.scouts + ' browser scouts' : ''));

  readPalette();
  syncToggles();
  initProtocolBadge();
  if (CFG.capacity_mode) capacityUI.render();
  if (CFG.rate_rps > 0) renderRate(null, null, {});
  renderProtocolOps([], {});
  scene.init();
  let last = performance.now();
  const loop = (now) => {
    const dt = Math.min(0.05, (now - last) / 1000);
    last = now;
    scene.update(dt);
    scene.draw();
    requestAnimationFrame(loop);
  };
  requestAnimationFrame(loop);
  coldStart().then(connect);
})();
