/* cann-ebpf landing page — real metric charts from docs/data JSON */
(function () {
  "use strict";

  var DATA_DIR = "data/";
  var cache = new Map();
  var instances = [];
  var pending = new Set();

  var C = {
    txt: "#e8ecf6",
    muted: "#8b93a7",
    dim: "#69718a",
    grid: "rgba(255,255,255,.055)",
    axis: "rgba(255,255,255,.14)",
    tipBg: "rgba(11,13,20,.97)"
  };

  var PALETTE = ["#8b7cff", "#2ad4f0", "#43e0a0", "#ffc760", "#ff7a9c", "#62a8ff", "#b79cff", "#38d6c0"];

  var CAT_COLOR = {
    handle: "#8b7cff",
    sync: "#2ad4f0",
    memory: "#62a8ff",
    event: "#ffc760",
    hccl: "#43e0a0",
    submit: "#ff7a9c"
  };

  var UNIT = {
    ratio: { t: function (v) { return +(v * 100).toFixed(2); }, s: " %" },
    bytes: { t: function (v) { return +(v / 1073741824).toFixed(2); }, s: " GiB" },
    mib: { t: function (v) { return +(v / 1048576).toFixed(1); }, s: " MiB" },
    watts: { t: function (v) { return +(+v).toFixed(1); }, s: " W" },
    celsius: { t: function (v) { return +(+v).toFixed(1); }, s: " °C" },
    mhz: { t: function (v) { return Math.round(v); }, s: " MHz" },
    volts: { t: function (v) { return +(+v).toFixed(2); }, s: " V" },
    count: { t: function (v) { return Math.round(v); }, s: "" },
    seconds: { t: function (v) { return +(+v).toFixed(2); }, s: " s" },
    raw: { t: function (v) { return +v; }, s: "" }
  };

  function $(s, r) { return (r || document).querySelector(s); }
  function $all(s, r) { return Array.prototype.slice.call((r || document).querySelectorAll(s)); }
  function fmtInt(n) { return new Intl.NumberFormat("en-US").format(Math.round(n)); }
  function fmtT(v) {
    if (v == null) return "";
    if (v >= 60) return +(v / 60).toFixed(1) + "m";
    return Math.round(v) + "s";
  }
  function prettyMetric(m) { return m.replace(/^npu_/, "").replace(/_total$/, "").replace(/_/g, " "); }

  function base() {
    return {
      animationDuration: 620,
      textStyle: {
        fontFamily: 'Inter, "Segoe UI", "PingFang SC", "Microsoft YaHei", sans-serif',
        color: C.muted,
        fontSize: 11
      },
      grid: { left: 6, right: 16, top: 14, bottom: 4, containLabel: true },
      tooltip: {
        trigger: "axis",
        backgroundColor: C.tipBg,
        borderColor: "rgba(255,255,255,.12)",
        borderWidth: 1,
        padding: [8, 11],
        textStyle: { color: C.txt, fontSize: 12 },
        axisPointer: { lineStyle: { color: "rgba(255,255,255,.30)", type: "dashed" } }
      }
    };
  }

  function xValueAxis() {
    return {
      type: "value",
      min: 0,
      max: "dataMax",
      axisLine: { lineStyle: { color: C.axis } },
      axisTick: { show: false },
      axisLabel: { color: C.dim, fontSize: 10, formatter: fmtT },
      splitLine: { show: false }
    };
  }

  function yValueAxis(unit) {
    var U = UNIT[unit] || UNIT.raw;
    return {
      type: "value",
      scale: true,
      axisLine: { show: false },
      axisTick: { show: false },
      axisLabel: { color: C.dim, fontSize: 10, formatter: function (v) { return v; } },
      splitLine: { lineStyle: { color: C.grid } },
      name: U.s.trim() || undefined,
      nameTextStyle: { color: C.dim, fontSize: 10, padding: [0, 0, 6, 0] }
    };
  }

  function gradient(color, top) {
    return new echarts.graphic.LinearGradient(0, 0, 0, 1, [
      { offset: 0, color: top || color.replace(")", ",.30)").replace("rgb", "rgba") },
      { offset: 1, color: "rgba(0,0,0,0)" }
    ]);
  }
  function areaGrad(hex) {
    return new echarts.graphic.LinearGradient(0, 0, 0, 1, [
      { offset: 0, color: hexToRgba(hex, 0.28) },
      { offset: 1, color: hexToRgba(hex, 0.01) }
    ]);
  }
  function hexToRgba(hex, a) {
    var n = parseInt(hex.slice(1), 16);
    return "rgba(" + ((n >> 16) & 255) + "," + ((n >> 8) & 255) + "," + (n & 255) + "," + a + ")";
  }

  /* ---------------- data ---------------- */
  async function load(file) {
    if (cache.has(file)) return cache.get(file);
    var p = fetch(DATA_DIR + file, { cache: "force-cache" }).then(function (r) {
      if (!r.ok) throw new Error("HTTP " + r.status + " " + file);
      return r.json();
    });
    cache.set(file, p);
    return p;
  }

  /* ---------------- builders ---------------- */
  function buildMetric(d, cfg) {
    var unit = cfg.unit || "raw";
    var U = UNIT[unit] || UNIT.raw;
    var names = Object.keys(d.series || {});
    var t = d.t || [];
    var o = base();
    var multi = names.length > 1;
    o.grid = { left: 6, right: 18, top: multi ? 28 : 12, bottom: 4, containLabel: true };
    o.tooltip.valueFormatter = function (v) { return v == null ? "—" : v + U.s; };
    if (multi) {
      o.legend = {
        type: "scroll", top: 0, itemWidth: 9, itemHeight: 9, itemGap: 10,
        textStyle: { color: C.muted, fontSize: 10 },
        pageIconColor: C.muted, pageTextStyle: { color: C.muted }, pageIconSize: 9
      };
    }
    o.xAxis = xValueAxis();
    o.yAxis = yValueAxis(unit);
    o.series = names.map(function (k, i) {
      var arr = d.series[k];
      var color = PALETTE[i % PALETTE.length];
      return {
        name: k,
        type: "line",
        showSymbol: false,
        symbol: "none",
        sampling: "lttb",
        lineStyle: { width: multi ? 1.4 : 1.9, color: color },
        itemStyle: { color: color },
        emphasis: { focus: "series" },
        areaStyle: multi ? null : { color: areaGrad(color) },
        data: arr.map(function (v, j) { return v == null ? null : [t[j], U.t(v)]; })
      };
    });
    return o;
  }

  function buildSingle(d, cfg) {
    var unit = cfg.unit || "raw";
    var U = UNIT[unit] || UNIT.raw;
    var t = d.t || [];
    var v = d.v || [];
    var o = base();
    o.grid = { left: 6, right: 16, top: 12, bottom: 4, containLabel: true };
    o.tooltip.valueFormatter = function (x) { return x == null ? "—" : x + U.s; };
    o.xAxis = xValueAxis();
    o.yAxis = yValueAxis(unit);
    o.series = [{
      type: "line",
      showSymbol: false,
      symbol: "none",
      sampling: "lttb",
      lineStyle: { width: 1.9, color: cfg.color || "#2ad4f0" },
      areaStyle: { color: areaGrad(cfg.color || "#2ad4f0") },
      data: v.map(function (val, j) { return val == null ? null : [t[j], U.t(val)]; })
    }];
    return o;
  }

  function buildBand(d, cfg) {
    var o = base();
    o.grid = { left: 6, right: 16, top: 26, bottom: 4, containLabel: true };
    o.legend = {
      top: 0, itemWidth: 12, itemHeight: 3, textStyle: { color: C.muted, fontSize: 10 }, itemGap: 14
    };
    o.tooltip.valueFormatter = function (v) { return v == null ? "—" : (+v).toFixed(3) + " ms"; };
    o.xAxis = xValueAxis();
    o.yAxis = {
      type: "log", min: 0.003, max: 20, scale: true,
      axisLine: { show: false }, axisTick: { show: false },
      axisLabel: { color: C.dim, fontSize: 10, formatter: function (v) { return v < 1 ? v.toFixed(2) : v.toFixed(0); } },
      splitLine: { lineStyle: { color: C.grid } },
      name: "ms", nameTextStyle: { color: C.dim, fontSize: 10 }
    };
    var defs = [
      ["p50", "#43e0a0"],
      ["p95", "#2ad4f0"],
      ["p99", "#8b7cff"]
    ];
    o.series = defs.map(function (df) {
      return {
        name: df[0], type: "line", showSymbol: false, symbol: "none",
        lineStyle: { width: df[0] === "p50" ? 1.3 : 1.9, color: df[1] },
        itemStyle: { color: df[1] },
        data: (d[df[0] + "_ms"] || []).map(function (v, j) { return [d.t[j], v]; })
      };
    });
    return o;
  }

  function buildFunctions(d, cfg) {
    var fns = (d.functions || []).slice().sort(function (a, b) { return b.total_ms - a.total_ms; }).slice(0, 12).reverse();
    var o = base();
    o.grid = { left: 6, right: 24, top: 8, bottom: 4, containLabel: true };
    o.tooltip = {
      trigger: "item", backgroundColor: C.tipBg, borderColor: "rgba(255,255,255,.12)", borderWidth: 1,
      padding: [8, 11], textStyle: { color: C.txt, fontSize: 12 },
      formatter: function (p) {
        var f = fns[p.dataIndex];
        return "<b>" + f.fn + "</b><br/>" + f.cat + " · " + fmtInt(f.n) + " 次<br/>" +
          "total " + f.total_ms.toFixed(1) + " ms<br/>" +
          "p50 " + f.p50_ms.toFixed(3) + " / p95 " + f.p95_ms.toFixed(3) + " / p99 " + f.p99_ms.toFixed(3) + " ms";
      }
    };
    o.xAxis = {
      type: "value", axisLine: { lineStyle: { color: C.axis } }, axisTick: { show: false },
      axisLabel: { color: C.dim, fontSize: 10, formatter: function (v) { return v + "ms"; } },
      splitLine: { lineStyle: { color: C.grid } }
    };
    o.yAxis = {
      type: "category", data: fns.map(function (f) { return f.fn; }),
      axisLine: { lineStyle: { color: C.axis } }, axisTick: { show: false },
      axisLabel: { color: C.muted, fontSize: 10, width: 128, overflow: "truncate" }
    };
    o.series = [{
      type: "bar", barWidth: "60%",
      data: fns.map(function (f) {
        return { value: +f.total_ms.toFixed(1), itemStyle: { color: CAT_COLOR[f.cat] || "#8b7cff", borderRadius: [0, 4, 4, 0] } };
      })
    }];
    return o;
  }

  function buildHeatmap(d, cfg) {
    var rows = d.rows || [], t = d.t || [];
    var data = [], max = 0;
    rows.forEach(function (r, y) {
      (r.p95_ms || []).forEach(function (v, x) {
        if (v != null) { data.push([x, y, +v.toFixed(3)]); if (v > max) max = v; }
      });
    });
    var o = base();
    o.grid = { left: 4, right: 14, top: 6, bottom: 48, containLabel: true };
    o.tooltip = {
      trigger: "item", backgroundColor: C.tipBg, borderColor: "rgba(255,255,255,.12)", borderWidth: 1,
      padding: [7, 10], textStyle: { color: C.txt, fontSize: 12 },
      formatter: function (p) {
        return rows[p.value[1]].fn + "<br/>" + fmtT(t[p.value[0]]) + " · p95 " + p.value[2] + " ms";
      }
    };
    o.xAxis = {
      type: "category", data: t.map(fmtT), splitArea: { show: false },
      axisLine: { lineStyle: { color: C.axis } }, axisTick: { show: false },
      axisLabel: { color: C.dim, fontSize: 9, interval: 9 }
    };
    o.yAxis = {
      type: "category", data: rows.map(function (r) { return r.fn; }),
      axisLine: { lineStyle: { color: C.axis } }, axisTick: { show: false },
      axisLabel: { color: C.muted, fontSize: 9.5, width: 118, overflow: "truncate" }
    };
    o.visualMap = {
      min: 0, max: Math.min(max || 12, 12), calculable: false, orient: "horizontal",
      left: "center", bottom: 2, itemWidth: 10, itemHeight: 84, precision: 1,
      textStyle: { color: C.dim, fontSize: 9 },
      inRange: { color: ["#10182a", "#2b2f7a", "#6a5cf0", "#2ad4f0"] }
    };
    o.series = [{
      type: "heatmap", data: data,
      itemStyle: { borderRadius: 1.5, borderColor: "rgba(5,6,11,.6)", borderWidth: 0.5 },
      emphasis: { itemStyle: { borderColor: "#fff", borderWidth: 1 } }
    }];
    return o;
  }

  function buildCdf(d, cfg) {
    var o = base();
    o.grid = { left: 6, right: 18, top: 12, bottom: 4, containLabel: true };
    o.tooltip.valueFormatter = function (v) { return (+v).toFixed(1) + " %"; };
    o.xAxis = {
      type: "log", min: 0.003, scale: true,
      axisLine: { lineStyle: { color: C.axis } }, axisTick: { show: false },
      axisLabel: { color: C.dim, fontSize: 9.5, formatter: function (v) { return v < 1 ? v.toFixed(2) : v.toFixed(0); } },
      splitLine: { lineStyle: { color: C.grid } }, name: "ms", nameTextStyle: { color: C.dim, fontSize: 10 }
    };
    o.yAxis = {
      type: "value", min: 0, max: 100, axisLine: { show: false }, axisTick: { show: false },
      axisLabel: { color: C.dim, fontSize: 9.5, formatter: "{value}%" },
      splitLine: { lineStyle: { color: C.grid } }
    };
    o.series = [{
      type: "line", showSymbol: false, symbol: "none",
      lineStyle: { width: 2, color: "#43e0a0" },
      areaStyle: { color: areaGrad("#43e0a0") },
      data: (d.d_ms || []).map(function (x, i) { return [x, d.pct[i]]; })
    }];
    return o;
  }

  function buildTreemap(d, cfg) {
    var root = d.root || { children: [] };
    var kids = (root.children || []).map(function (c) {
      return {
        name: c.name,
        value: +(c.duration_ms || 0).toFixed(1),
        count: c.count,
        itemStyle: { color: CAT_COLOR[c.category] || "#8b7cff" }
      };
    });
    var o = base();
    o.tooltip = {
      backgroundColor: C.tipBg, borderColor: "rgba(255,255,255,.12)", borderWidth: 1,
      padding: [8, 11], textStyle: { color: C.txt, fontSize: 12 },
      formatter: function (p) {
        return "<b>" + p.name + "</b><br/>" + (p.value / 1000).toFixed(2) + " s · " + fmtInt(p.data.count) + " 次";
      }
    };
    o.series = [{
      type: "treemap", roam: false, nodeClick: false, breadcrumb: { show: false },
      left: 0, right: 0, top: 0, bottom: 0, width: "100%", height: "100%",
      label: {
        show: true, color: "#fff", fontSize: 10, lineHeight: 13,
        formatter: function (p) { return p.name + "\n" + (p.value / 1000).toFixed(1) + "s"; }
      },
      upperLabel: { show: false },
      itemStyle: { borderColor: "#0a0b12", borderWidth: 1.5, gapWidth: 2 },
      data: kids
    }];
    return o;
  }

  function buildLanes(d, cfg) {
    var lanes = d.lanes || [];
    var o = base();
    o.grid = { left: 6, right: 16, top: 12, bottom: 4, containLabel: true };
    o.tooltip = {
      trigger: "item", backgroundColor: C.tipBg, borderColor: "rgba(255,255,255,.12)", borderWidth: 1,
      padding: [8, 11], textStyle: { color: C.txt, fontSize: 12 },
      formatter: function (p) {
        var l = lanes[p.dataIndex];
        return "tid " + l.tid + "<br/>" + fmtInt(l.n) + " spans<br/>total " + l.total_ms.toFixed(0) + " ms<br/>p95 " + l.p95_ms.toFixed(4) + " ms";
      }
    };
    o.xAxis = {
      type: "category", data: lanes.map(function (l) { return String(l.tid).slice(-5); }),
      axisLine: { lineStyle: { color: C.axis } }, axisTick: { show: false },
      axisLabel: { color: C.dim, fontSize: 9.5, rotate: 0 }
    };
    o.yAxis = {
      type: "value", scale: true, axisLine: { show: false }, axisTick: { show: false },
      axisLabel: { color: C.dim, fontSize: 9.5, formatter: function (v) { return v >= 1000 ? (v / 1000).toFixed(0) + "k" : v; } },
      splitLine: { lineStyle: { color: C.grid } }
    };
    o.series = [{
      type: "bar", barWidth: "56%",
      itemStyle: {
        borderRadius: [4, 4, 0, 0],
        color: new echarts.graphic.LinearGradient(0, 0, 0, 1, [
          { offset: 0, color: "#2ad4f0" }, { offset: 1, color: "#6a5cf0" }
        ])
      },
      data: lanes.map(function (l) { return l.n; })
    }];
    return o;
  }

  function buildCohort(d, cfg) {
    var rows = (d.rows || []).filter(function (r) { return r.kind === "function"; }).slice(0, 8).reverse();
    var o = base();
    o.grid = { left: 6, right: 18, top: 26, bottom: 4, containLabel: true };
    o.legend = { top: 0, itemWidth: 9, itemHeight: 9, textStyle: { color: C.muted, fontSize: 10 }, itemGap: 12 };
    o.tooltip.valueFormatter = function (v) { return (+v).toFixed(1) + " %"; };
    o.xAxis = {
      type: "value", axisLine: { lineStyle: { color: C.axis } }, axisTick: { show: false },
      axisLabel: { color: C.dim, fontSize: 9.5, formatter: "{value}%" },
      splitLine: { lineStyle: { color: C.grid } }
    };
    o.yAxis = {
      type: "category", data: rows.map(function (r) { return r.label; }),
      axisLine: { lineStyle: { color: C.axis } }, axisTick: { show: false },
      axisLabel: { color: C.muted, fontSize: 9.5, width: 118, overflow: "truncate" }
    };
    o.series = [
      { name: "慢 cohort", type: "bar", data: rows.map(function (r) { return +r.slow_pct.toFixed(1); }), itemStyle: { color: "#ff7a9c", borderRadius: [0, 3, 3, 0] }, barWidth: "36%" },
      { name: "典型 cohort", type: "bar", data: rows.map(function (r) { return +r.typical_pct.toFixed(1); }), itemStyle: { color: "#2ad4f0", borderRadius: [0, 3, 3, 0] }, barWidth: "36%" }
    ];
    return o;
  }

  function buildOffcpu(d, cfg) {
    var edges = [0.01, 0.1, 0.5, 1, 2, 5, 10, 50, 100];
    var labels = ["<0.01", "0.01–0.1", "0.1–0.5", "0.5–1", "1–2", "2–5", "5–10", "10–50", "≥50"];
    var counts = new Array(edges.length + 1).fill(0);
    (d.rows || []).forEach(function (r) {
      var x = r.off_cpu_ms || 0, idx = edges.length;
      for (var i = 0; i < edges.length; i++) { if (x < edges[i]) { idx = i; break; } }
      counts[idx]++;
    });
    var o = base();
    o.grid = { left: 6, right: 16, top: 12, bottom: 4, containLabel: true };
    o.tooltip = {
      trigger: "axis", backgroundColor: C.tipBg, borderColor: "rgba(255,255,255,.12)", borderWidth: 1,
      padding: [8, 11], textStyle: { color: C.txt, fontSize: 12 },
      valueFormatter: function (v) { return fmtInt(v) + " 段"; }
    };
    o.xAxis = {
      type: "category", data: labels,
      axisLine: { lineStyle: { color: C.axis } }, axisTick: { show: false },
      axisLabel: { color: C.dim, fontSize: 9, interval: 0, rotate: 30 }
    };
    o.yAxis = {
      type: "value", axisLine: { show: false }, axisTick: { show: false },
      axisLabel: { color: C.dim, fontSize: 9.5, formatter: function (v) { return v >= 1000 ? (v / 1000).toFixed(1) + "k" : v; } },
      splitLine: { lineStyle: { color: C.grid } }
    };
    o.series = [{
      type: "bar", barWidth: "62%",
      itemStyle: {
        borderRadius: [4, 4, 0, 0],
        color: new echarts.graphic.LinearGradient(0, 0, 0, 1, [
          { offset: 0, color: "#ffc760" }, { offset: 1, color: "#ff7a9c" }
        ])
      },
      data: counts
    }];
    return o;
  }

  function buildStacks(d, cfg) {
    var self = (d.top_self || []).slice(0, 12).reverse();
    var o = base();
    o.grid = { left: 6, right: 22, top: 8, bottom: 4, containLabel: true };
    o.tooltip = {
      trigger: "item", backgroundColor: C.tipBg, borderColor: "rgba(255,255,255,.12)", borderWidth: 1,
      padding: [8, 11], textStyle: { color: C.txt, fontSize: 12 },
      formatter: function (p) { return "<b>" + self[p.dataIndex].frame + "</b><br/>" + fmtInt(self[p.dataIndex].n) + " samples (self)"; }
    };
    o.xAxis = {
      type: "value", axisLine: { lineStyle: { color: C.axis } }, axisTick: { show: false },
      axisLabel: { color: C.dim, fontSize: 9.5, formatter: function (v) { return v >= 1000 ? (v / 1000).toFixed(1) + "k" : v; } },
      splitLine: { lineStyle: { color: C.grid } }
    };
    o.yAxis = {
      type: "category", data: self.map(function (s) { return s.frame; }),
      axisLine: { lineStyle: { color: C.axis } }, axisTick: { show: false },
      axisLabel: { color: C.muted, fontSize: 9.5, width: 132, overflow: "truncate" }
    };
    o.series = [{
      type: "bar", barWidth: "60%",
      itemStyle: {
        borderRadius: [0, 4, 4, 0],
        color: new echarts.graphic.LinearGradient(0, 0, 1, 0, [
          { offset: 0, color: "#6a5cf0" }, { offset: 1, color: "#2ad4f0" }
        ])
      },
      data: self.map(function (s) { return s.n; })
    }];
    return o;
  }

  function buildScatter(d, cfg) {
    var cats = {};
    var order = [];
    (d.cat || []).forEach(function (c) { if (!cats[c]) { cats[c] = []; order.push(c); } });
    (d.t || []).forEach(function (t, i) {
      var c = d.cat[i] || "other";
      if (!cats[c]) { cats[c] = []; order.push(c); }
      cats[c].push([t, d.d_ms[i], d.fn ? d.fn[i] : ""]);
    });
    var o = base();
    o.grid = { left: 6, right: 16, top: 26, bottom: 4, containLabel: true };
    o.legend = { type: "scroll", top: 0, itemWidth: 8, itemHeight: 8, textStyle: { color: C.muted, fontSize: 10 }, itemGap: 12 };
    o.tooltip = {
      trigger: "item", backgroundColor: C.tipBg, borderColor: "rgba(255,255,255,.12)", borderWidth: 1,
      padding: [8, 11], textStyle: { color: C.txt, fontSize: 12 },
      formatter: function (p) { return (p.data[2] ? "<b>" + p.data[2] + "</b><br/>" : "") + fmtT(p.data[0]) + " · " + (+p.data[1]).toFixed(3) + " ms"; }
    };
    o.xAxis = xValueAxis();
    o.yAxis = {
      type: "log", min: 0.003, scale: true, axisLine: { show: false }, axisTick: { show: false },
      axisLabel: { color: C.dim, fontSize: 10, formatter: function (v) { return v < 1 ? v.toFixed(2) : v.toFixed(0); } },
      splitLine: { lineStyle: { color: C.grid } }, name: "ms", nameTextStyle: { color: C.dim, fontSize: 10 }
    };
    o.series = order.map(function (c, i) {
      return {
        name: c, type: "scatter", symbolSize: 4.6, large: true, largeThreshold: 1200,
        itemStyle: { color: CAT_COLOR[c] || PALETTE[i % PALETTE.length], opacity: 0.6 },
        data: cats[c]
      };
    });
    return o;
  }

  function buildDriver(d, cfg) {
    var rows = [];
    var metrics = d.metrics || {};
    Object.keys(metrics).forEach(function (m, mi) {
      var series = metrics[m].series || {};
      Object.keys(series).forEach(function (sym) {
        var vals = series[sym];
        var v = Array.isArray(vals) ? vals[vals.length - 1] : vals;
        rows.push({ label: prettyMetric(m) + " · " + sym, value: +v, mi: mi });
      });
    });
    rows.sort(function (a, b) { return b.value - a.value; });
    rows = rows.slice(0, 11).reverse();
    var o = base();
    o.grid = { left: 6, right: 26, top: 8, bottom: 4, containLabel: true };
    o.tooltip = {
      trigger: "item", backgroundColor: C.tipBg, borderColor: "rgba(255,255,255,.12)", borderWidth: 1,
      padding: [8, 11], textStyle: { color: C.txt, fontSize: 12 },
      formatter: function (p) { return "<b>" + rows[p.dataIndex].label + "</b><br/>" + fmtInt(rows[p.dataIndex].value) + " 次（累计）"; }
    };
    o.xAxis = {
      type: "log", min: 1, scale: true,
      axisLine: { lineStyle: { color: C.axis } }, axisTick: { show: false },
      axisLabel: { color: C.dim, fontSize: 9.5, formatter: function (v) { return v >= 1000 ? (v / 1000).toFixed(0) + "k" : v; } },
      splitLine: { lineStyle: { color: C.grid } }
    };
    o.yAxis = {
      type: "category", data: rows.map(function (r) { return r.label; }),
      axisLine: { lineStyle: { color: C.axis } }, axisTick: { show: false },
      axisLabel: { color: C.muted, fontSize: 9, width: 150, overflow: "truncate" }
    };
    o.series = [{
      type: "bar", barWidth: "58%",
      itemStyle: { borderRadius: [0, 4, 4, 0], color: "#62a8ff" },
      data: rows.map(function (r) { return { value: r.value, itemStyle: { color: PALETTE[r.mi % PALETTE.length] } }; })
    }];
    return o;
  }

  function buildHeroSpark(d) {
    var t = d.t || [], p = d.p95_ms || [];
    var o = base();
    o.animation = false;
    o.grid = { left: 0, right: 0, top: 4, bottom: 0 };
    o.tooltip = { show: false };
    o.xAxis = { type: "value", show: false, min: 0, max: "dataMax" };
    o.yAxis = { type: "value", show: false, scale: true };
    o.series = [{
      type: "line", showSymbol: false, symbol: "none", smooth: true,
      lineStyle: { width: 1.8, color: "#2ad4f0" },
      areaStyle: { color: areaGrad("#2ad4f0") },
      data: t.map(function (x, i) { return [x, p[i]]; })
    }];
    return o;
  }

  var BUILDERS = {
    metric: buildMetric,
    single: buildSingle,
    band: buildBand,
    functions: buildFunctions,
    heatmap: buildHeatmap,
    cdf: buildCdf,
    treemap: buildTreemap,
    lanes: buildLanes,
    cohort: buildCohort,
    offcpu: buildOffcpu,
    stacks: buildStacks,
    scatter: buildScatter,
    driver: buildDriver,
    heroSpark: buildHeroSpark
  };

  /* ---------------- render ---------------- */
  async function renderChart(el, cfg) {
    if (el.dataset.state === "done" || el.dataset.state === "loading") return;
    el.dataset.state = "loading";
    el.innerHTML = '<div class="chart-fallback">加载中…</div>';
    try {
      var data = await load(cfg.file);
      el.innerHTML = "";
      if (cfg.kind === "summary") {
        el.appendChild(buildSummaryTiles(data));
        el.dataset.state = "done";
        return;
      }
      if (cfg.kind === "health") {
        el.appendChild(buildHealthTiles(data));
        el.dataset.state = "done";
        return;
      }
      var chart = echarts.init(el, null, { renderer: "canvas" });
      var opt = BUILDERS[cfg.kind](data, cfg);
      chart.setOption(opt);
      el.__chart = chart;
      instances.push(chart);
      el.dataset.state = "done";
      pending.delete(el);
    } catch (err) {
      console.warn("[cann-ebpf] chart failed:", cfg.file, err);
      el.innerHTML = '<div class="chart-fallback">数据不可用</div>';
      el.dataset.state = "error";
      pending.delete(el);
    }
  }

  function buildSummaryTiles(d) {
    var wrap = document.createElement("div");
    wrap.className = "health-tiles";
    function tile(k, v, cls) {
      var el = document.createElement("div");
      el.className = "health-tile";
      el.innerHTML = '<div class="hk">' + k + '</div><div class="hv ' + (cls || "") + '">' + v + "</div>";
      return el;
    }
    wrap.appendChild(tile("p50", (d.p50_ms).toFixed(4) + " ms"));
    wrap.appendChild(tile("p95", (d.p95_ms).toFixed(4) + " ms"));
    wrap.appendChild(tile("p99", (d.p99_ms).toFixed(3) + " ms"));
    wrap.appendChild(tile("max", (d.max_ms).toFixed(2) + " ms"));
    wrap.appendChild(tile("total", (d.total_ms / 1000).toFixed(1) + " s"));
    wrap.appendChild(tile("off-CPU", (d.offcpu_total_ms / 1000).toFixed(2) + " s"));
    var foot = document.createElement("div");
    foot.style.cssText = "grid-column:1/-1;font-family:var(--mono);font-size:10.5px;color:var(--dim);padding-top:2px";
    foot.textContent = fmtInt(d.spans) + " spans · " + d.window_s.toFixed(1) + " s · " + d.functions + " fn · " + d.tids + " tids";
    wrap.appendChild(foot);
    return wrap;
  }

  function buildHealthTiles(d) {
    var wrap = document.createElement("div");
    wrap.className = "health-tiles";
    var series = d.series || {};
    Object.keys(series).forEach(function (k) {
      var arr = series[k];
      var v = Array.isArray(arr) ? arr[arr.length - 1] : arr;
      var name = k.replace(/^npu_driver_/, "").replace(/_total$/, "").replace(/_/g, " ");
      var cls = "";
      if (/error|drop|missing/.test(k)) cls = (+v === 0 ? "ok" : "warn");
      var el = document.createElement("div");
      el.className = "health-tile";
      el.innerHTML = '<div class="hk">' + name + '</div><div class="hv ' + cls + '">' + fmtInt(v) + "</div>";
      wrap.appendChild(el);
    });
    return wrap;
  }

  /* ---------------- card factory ---------------- */
  function makeCard(cfg) {
    var fig = document.createElement("figure");
    fig.className = "chart-card " + (cfg.cls || "") + " reveal";
    var h = fig.querySelector ? null : null;
    var header = document.createElement("header");
    var left = document.createElement("div");
    left.innerHTML = '<h4></h4><p class="sub"></p>';
    left.querySelector("h4").textContent = cfg.t;
    left.querySelector(".sub").textContent = cfg.s || "";
    var src = document.createElement("span");
    src.className = "src";
    src.textContent = cfg.src || "";
    header.appendChild(left);
    header.appendChild(src);

    var chart = document.createElement("div");
    chart.className = "chart" + (cfg.h ? " " + cfg.h : "");

    fig.appendChild(header);
    fig.appendChild(chart);

    var ex = (window.CANN_EXPLANATIONS || {})[cfg.file];
    if (ex) {
      var det = document.createElement("details");
      det.className = "explain";
      det.innerHTML = '<summary>指标说明</summary><div class="explain-body">' + ex + "</div>";
      fig.appendChild(det);
    }
    return { fig: fig, chart: chart };
  }

  function buildGroup(container, list, opts) {
    if (!container) return;
    list.forEach(function (cfg) {
      var mk = makeCard(cfg);
      container.appendChild(mk.fig);
      pending.add(mk.chart);
      mk.chart.__cfg = cfg;
      mk.chart.__fig = mk.fig;
      if (opts && opts.tabPanel) mk.fig.dataset.tabPanel = opts.tabPanel;
    });
  }

  /* ---------------- catalog ---------------- */
  var HOST = [
    { t: "延迟分位带", s: "p50 / p95 / p99 随采集时间变化（对数轴）", src: "host span", kind: "band", file: "spans-band.json", cls: "span-8", h: "tall" },
    { t: "延迟分位数", s: "10 分钟全量 span · p50/p95/p99/max", src: "summary", kind: "summary", file: "spans-summary.json", cls: "span-4", h: "tall" },
    { t: "函数耗时排行", s: "按累计 host 耗时排序 · Top 12", src: "host span", kind: "functions", file: "spans-functions.json", cls: "span-6", h: "tall" },
    { t: "时间 × 函数热力图", s: "每个时间桶的 p95 时延", src: "host span", kind: "heatmap", file: "spans-heatmap.json", cls: "span-6", h: "tall" },
    { t: "延迟 CDF", s: "全量 span 的延迟累积分布（对数 x 轴）", src: "host span", kind: "cdf", file: "spans-cdf.json" },
    { t: "函数耗时占比", s: "host 函数聚合（推断，非算子级）", src: "host span", kind: "treemap", file: "v-treemap.json" },
    { t: "线程泳道", s: "每个 host 线程的 span 数量与 p95", src: "host span", kind: "lanes", file: "spans-lanes.json" },
    { t: "off-CPU 分布", s: "离 CPU 时长直方图（抽样 1,625 / 423,681）", src: "off-CPU", kind: "offcpu", file: "v-offcpu.json" },
    { t: "尾延迟 cohort", s: "慢 cohort 与典型 cohort 的函数构成", src: "host span", kind: "cohort", file: "v-cohort.json" },
    { t: "内核栈 Top self", s: "自采样帧排名 · 61,053 samples", src: "perf_event", kind: "stacks", file: "stacks.json" },
    { t: "延迟散点", s: "每个 host span 的时延（抽样 6,027 点，按类别着色）", src: "host span", kind: "scatter", file: "spans-scatter.json", cls: "span-12", h: "tall" }
  ];

  var DEVICE = [
    { t: "AICore 利用率", s: "8 张卡 · AI Cube 利用率", src: "DCMI", kind: "metric", unit: "ratio", file: "m-npu_aicore_utilization_ratio.json", cls: "span-6", h: "tall" },
    { t: "功耗", s: "8 张卡 · 瓦特", src: "DCMI", kind: "metric", unit: "watts", file: "m-npu_power_watts.json", cls: "span-6", h: "tall" },
    { t: "AI Vector 利用率", s: "8 张卡", src: "DCMI", kind: "metric", unit: "ratio", file: "m-npu_aivector_utilization_ratio.json" },
    { t: "AI CPU 利用率", s: "8 张卡", src: "DCMI", kind: "metric", unit: "ratio", file: "m-npu_aicpu_utilization_ratio.json" },
    { t: "Control CPU 利用率", s: "8 张卡", src: "DCMI", kind: "metric", unit: "ratio", file: "m-npu_ctrlcpu_utilization_ratio.json" },
    { t: "HBM 使用率", s: "8 张卡", src: "DCMI", kind: "metric", unit: "ratio", file: "m-npu_hbm_used_ratio.json" },
    { t: "HBM 带宽利用率", s: "8 张卡", src: "DCMI", kind: "metric", unit: "ratio", file: "m-npu_hbm_bandwidth_util_ratio.json" },
    { t: "HBM 已用容量", s: "8 张卡 · GiB", src: "DCMI", kind: "metric", unit: "bytes", file: "m-npu_hbm_used_bytes.json" },
    { t: "AICore 频率", s: "8 张卡 · MHz", src: "DCMI", kind: "metric", unit: "mhz", file: "m-npu_aicore_clock_mhz.json" },
    { t: "HBM 频率", s: "8 张卡 · MHz", src: "DCMI", kind: "metric", unit: "mhz", file: "m-npu_hbm_clock_mhz.json" },
    { t: "温度", s: "8 张卡 · °C", src: "DCMI", kind: "metric", unit: "celsius", file: "m-npu_temperature_celsius.json" },
    { t: "HBM 温度", s: "8 张卡 · °C", src: "DCMI", kind: "metric", unit: "celsius", file: "m-npu_hbm_temperature_celsius.json" },
    { t: "电压", s: "8 张卡 · V", src: "DCMI", kind: "metric", unit: "volts", file: "m-npu_voltage_volts.json" },
    { t: "整卡综合利用率", s: "8 张卡", src: "DCMI", kind: "metric", unit: "ratio", file: "m-npu_utilization_ratio.json" },
    { t: "AICore 频率比", s: "8 张卡", src: "DCMI", kind: "metric", unit: "ratio", file: "m-npu_aicore_clock_ratio.json" },
    { t: "ECC 单比特错误", s: "8 张卡 · 应长期为 0", src: "DCMI", kind: "metric", unit: "count", file: "m-npu_hbm_ecc_single_bit_errors.json" },
    { t: "ECC 双比特错误", s: "8 张卡 · 应长期为 0", src: "DCMI", kind: "metric", unit: "count", file: "m-npu_hbm_ecc_double_bit_errors.json" },
    { t: "PCIe retry", s: "8 张卡 · 累计", src: "DCMI", kind: "metric", unit: "count", file: "m-npu_pcie_retry_total.json" },
    { t: "PCIe RX 错误", s: "8 张卡 · 累计", src: "DCMI", kind: "metric", unit: "count", file: "m-npu_pcie_rx_errors_total.json" },
    { t: "健康错误计数", s: "8 张卡", src: "DCMI", kind: "metric", unit: "count", file: "m-npu_health_error_count.json" },
    { t: "HCCS 链路速率", s: "8 张卡 · 逐 lane", src: "npu-smi", kind: "metric", unit: "raw", file: "h-npu_hccs_link_speed.json" },
    { t: "HCCS TX 字节", s: "8 张卡 · 累计 · GiB", src: "npu-smi", kind: "metric", unit: "bytes", file: "h-npu_hccs_tx_bytes_total.json" },
    { t: "HCCS RX 字节", s: "8 张卡 · 累计 · GiB", src: "npu-smi", kind: "metric", unit: "bytes", file: "h-npu_hccs_rx_bytes_total.json" },
    { t: "HCCS retry", s: "8 张卡 · 应长期为 0", src: "npu-smi", kind: "metric", unit: "count", file: "h-npu_hccs_retry_total.json" },
    { t: "HCCS error", s: "8 张卡 · 应长期为 0", src: "npu-smi", kind: "metric", unit: "count", file: "h-npu_hccs_error_total.json" },
    { t: "HCCS healthy", s: "8 张卡 · 链路健康", src: "npu-smi", kind: "metric", unit: "count", file: "h-npu_hccs_healthy.json" }
  ];

  var PROC = [
    { t: "CPU user 时间", s: "/proc/<pid>/stat · 累计秒", src: "procfs", kind: "single", unit: "seconds", file: "p-proc_cpu_user_seconds.json", color: "#8b7cff" },
    { t: "CPU system 时间", s: "/proc/<pid>/stat · 累计秒", src: "procfs", kind: "single", unit: "seconds", file: "p-proc_cpu_system_seconds.json", color: "#2ad4f0" },
    { t: "RSS", s: "常驻内存 · MiB", src: "procfs", kind: "single", unit: "mib", file: "p-proc_rss_bytes.json", color: "#43e0a0" },
    { t: "线程数", s: "/proc/<pid>/status", src: "procfs", kind: "single", unit: "count", file: "p-proc_threads.json", color: "#ffc760" },
    { t: "文件描述符", s: "/proc/<pid>/fd", src: "procfs", kind: "single", unit: "count", file: "p-proc_fds.json", color: "#62a8ff" },
    { t: "调度延迟", s: "sched run delay · 秒", src: "procfs", kind: "single", unit: "seconds", file: "p-proc_sched_run_delay_seconds.json", color: "#ff7a9c" },
    { t: "自愿上下文切换", s: "累计次数", src: "procfs", kind: "single", unit: "count", file: "p-proc_context_switches_voluntary_total.json", color: "#b79cff" },
    { t: "读 IO", s: "累计字节 · GiB", src: "procfs", kind: "single", unit: "bytes", file: "p-proc_io_read_bytes.json", color: "#38d6c0" },
    { t: "写 IO", s: "累计字节 · GiB", src: "procfs", kind: "single", unit: "bytes", file: "p-proc_io_write_bytes.json", color: "#ff9f6b" }
  ];

  var SYSTEM = [
    { t: "load1", s: "1 分钟负载", src: "procfs", kind: "single", unit: "raw", file: "s-node_load1.json", color: "#2ad4f0" },
    { t: "load5", s: "5 分钟负载", src: "procfs", kind: "single", unit: "raw", file: "s-node_load5.json", color: "#8b7cff" },
    { t: "CPU 时间", s: "node cpu seconds total · 累计", src: "procfs", kind: "single", unit: "seconds", file: "s-node_cpu_seconds_total.json", color: "#43e0a0" },
    { t: "可用内存", s: "MemAvailable · GiB", src: "procfs", kind: "single", unit: "bytes", file: "s-node_memory_mem_available_bytes.json", color: "#2ad4f0" },
    { t: "总内存", s: "MemTotal · GiB", src: "procfs", kind: "single", unit: "bytes", file: "s-node_memory_mem_total_bytes.json", color: "#8b7cff" },
    { t: "CPU PSI (some, 60s)", s: "压力失速 · %", src: "procfs", kind: "single", unit: "raw", file: "s-node_pressure_cpu_some_avg60.json", color: "#ffc760" },
    { t: "IO PSI (some, 60s)", s: "压力失速 · %", src: "procfs", kind: "single", unit: "raw", file: "s-node_pressure_io_some_avg60.json", color: "#ff7a9c" },
    { t: "内存 PSI (some, 60s)", s: "压力失速 · %", src: "procfs", kind: "single", unit: "raw", file: "s-node_pressure_memory_some_avg60.json", color: "#43e0a0" },
    { t: "可运行任务", s: "runnable tasks", src: "procfs", kind: "single", unit: "count", file: "s-node_runnable_tasks.json", color: "#62a8ff" },
    { t: "磁盘读", s: "累计字节 · GiB", src: "procfs", kind: "single", unit: "bytes", file: "s-node_disk_read_bytes_total.json", color: "#38d6c0" },
    { t: "磁盘写", s: "累计字节 · GiB", src: "procfs", kind: "single", unit: "bytes", file: "s-node_disk_written_bytes_total.json", color: "#ff9f6b" }
  ];

  var ORINFER = [
    { t: "运行中请求", s: "orinfer_requests_running", src: "Prometheus", kind: "single", unit: "count", file: "o-orinfer_requests_running.json", color: "#43e0a0" },
    { t: "等待中请求", s: "orinfer_requests_waiting", src: "Prometheus", kind: "single", unit: "count", file: "o-orinfer_requests_waiting.json", color: "#ffc760" },
    { t: "计算时间", s: "orinfer_compute_seconds_total · 累计秒", src: "Prometheus", kind: "single", unit: "seconds", file: "o-orinfer_compute_seconds_total.json", color: "#2ad4f0" },
    { t: "生成 token", s: "orinfer_generated_tokens_total · 累计", src: "Prometheus", kind: "single", unit: "count", file: "o-orinfer_generated_tokens_total.json", color: "#8b7cff" },
    { t: "Prompt token", s: "orinfer_prompt_tokens_total · 累计", src: "Prometheus", kind: "single", unit: "count", file: "o-orinfer_prompt_tokens_total.json", color: "#62a8ff" },
    { t: "Admission 时间", s: "orinfer_admission_seconds_total · 累计秒", src: "Prometheus", kind: "single", unit: "seconds", file: "o-orinfer_admission_seconds_total.json", color: "#ff7a9c" }
  ];

  var DRIVER = [
    { t: "ioctl 入口", s: "trs / devmm / hdcdrv 等 handler", src: "kprobe", kind: "driver", file: "d-ioctl.json", cls: "span-6", h: "tall" },
    { t: "HDC 通道", s: "send / recv / submit / alloc", src: "kprobe", kind: "driver", file: "d-hdc.json", cls: "span-6", h: "tall" },
    { t: "任务门铃", s: "submit / doorbell / done", src: "kprobe", kind: "driver", file: "d-task.json", cls: "span-4", h: "tall" },
    { t: "DMA / IOVA", s: "map / unmap / iova alloc", src: "kprobe", kind: "driver", file: "d-dma_iova.json", cls: "span-4", h: "tall" },
    { t: "采集器健康", s: "BPF entries/exits · 丢包计数", src: "kprobe", kind: "health", file: "d-health.json", cls: "span-4", h: "tall" }
  ];

  /* ---------------- wiring ---------------- */
  function animateCount(el) {
    var target = parseFloat(el.dataset.count || "0");
    var decimals = parseInt(el.dataset.decimals || "0", 10);
    var suffix = el.dataset.suffix || "";
    var prefix = el.dataset.prefix || "";
    var dur = 1200, t0 = performance.now();
    function frame(now) {
      var k = Math.min(1, (now - t0) / dur);
      var e = 1 - Math.pow(1 - k, 3);
      var v = target * e;
      var s = decimals > 0
        ? v.toFixed(decimals)
        : new Intl.NumberFormat("en-US").format(Math.round(v));
      el.textContent = prefix + s + suffix;
      if (k < 1) requestAnimationFrame(frame);
    }
    requestAnimationFrame(frame);
  }

  function setupReveal() {
    var els = $all(".reveal");
    if (!("IntersectionObserver" in window)) { els.forEach(function (e) { e.classList.add("in"); }); return; }
    var ro = new IntersectionObserver(function (entries) {
      entries.forEach(function (en) {
        if (en.isIntersecting) { en.target.classList.add("in"); ro.unobserve(en.target); }
      });
    }, { threshold: 0.08, rootMargin: "0px 0px -40px 0px" });
    els.forEach(function (e) { ro.observe(e); });
  }

  function setupChartObserver() {
    var co = new IntersectionObserver(function (entries) {
      entries.forEach(function (en) {
        if (en.isIntersecting) {
          var el = en.target;
          renderChart(el, el.__cfg);
          co.unobserve(el);
        }
      });
    }, { rootMargin: "220px 0px 220px 0px", threshold: 0.01 });
    pending.forEach(function (el) { co.observe(el); });
    window.__chartObs = co;
  }

  function setupTabs() {
    var tabs = $all("#metricTabs .tab");
    tabs.forEach(function (tab) {
      tab.addEventListener("click", function () {
        tabs.forEach(function (t) { t.classList.remove("active"); });
        tab.classList.add("active");
        var key = tab.dataset.tab;
        $all(".tab-panel").forEach(function (p) { p.classList.remove("active"); });
        var panel = $("#panel-" + key);
        if (panel) panel.classList.add("active");
        if (panel) $all(".reveal", panel).forEach(function (e) { e.classList.add("in"); });
        // render any pending charts inside this panel now that it is visible
        $all(".chart", panel).forEach(function (el) {
          if (el.__cfg && el.dataset.state !== "done") {
            if (window.__chartObs) window.__chartObs.unobserve(el);
            renderChart(el, el.__cfg);
          } else if (el.__chart) {
            setTimeout(function () { el.__chart.resize(); }, 30);
          }
        });
      });
    });
  }

  function setupNav() {
    var nav = $("#nav"), btn = $("#navToggle");
    if (btn) btn.addEventListener("click", function () {
      nav.classList.toggle("mobile-open");
      btn.setAttribute("aria-expanded", nav.classList.contains("mobile-open") ? "true" : "false");
    });
    $all("#navLinks a").forEach(function (a) {
      a.addEventListener("click", function () { nav.classList.remove("mobile-open"); });
    });
  }

  function setupResize() {
    var raf = null;
    window.addEventListener("resize", function () {
      if (raf) cancelAnimationFrame(raf);
      raf = requestAnimationFrame(function () {
        instances.forEach(function (c) { try { c.resize(); } catch (e) {} });
      });
    });
  }

  function init() {
    buildGroup($("#gridHost"), HOST);
    buildGroup($("#gridDevice"), DEVICE);
    buildGroup($("#gridProc"), PROC, { tabPanel: "proc" });
    buildGroup($("#gridSystem"), SYSTEM, { tabPanel: "system" });
    buildGroup($("#gridOrinfer"), ORINFER, { tabPanel: "orinfer" });
    buildGroup($("#gridDriver"), DRIVER, { tabPanel: "driver" });

    // hero spark
    var hspark = $("#heroSpark");
    if (hspark) { hspark.__cfg = { kind: "heroSpark", file: "spans-band.json" }; pending.add(hspark); }

    setupNav();
    setupTabs();
    setupReveal();
    setupChartObserver();
    setupResize();

    $all(".stat .num").forEach(animateCount);
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", init);
  } else {
    init();
  }
})();
