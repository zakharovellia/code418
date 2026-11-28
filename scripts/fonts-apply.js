// Перепривязка текста с gfont-* на загруженные custom-* шрифты.
// Запускать после dry-run. Ничего не удаляет, только меняет ссылку на шрифт.
const FAMILIES = {                                  // family (lower) -> ожидаемые веса
  "jetbrains mono": ["400","500","600","700","800"],
  "inter tight":    ["400","500","600"],
  "inter":          ["600"],
  "ibm plex mono":  ["500","600"],
  "azeret mono":    ["400","700","800","900"],
  "chakra petch":   ["700"],
  "space grotesk":  ["600","700"],
  "silkscreen":     ["700"],
  "unbounded":      ["700","800"],
  "oxanium":        ["700"],
};

const all = penpot.fonts.all || [];
const custom = all.filter(f => !/^gfont-/.test(f.fontId));

// family -> weight -> {font, variant}
const index = {};
for (const f of custom) {
  const fam = String(f.fontFamily || f.name).toLowerCase().trim();
  if (!FAMILIES[fam]) continue;
  const bucket = (index[fam] = index[fam] || {});
  for (const v of (f.variants || [])) {
    if (v.fontStyle && v.fontStyle !== "normal") continue;
    const w = String(v.fontWeight);
    if (!bucket[w]) bucket[w] = { font: f, variant: v };
  }
}

const nearest = (fam, w) => {
  const bucket = index[fam]; if (!bucket) return null;
  const target = parseInt(w, 10) || 400;
  let best = null, bestD = 1e9;
  for (const k of Object.keys(bucket)) {
    const d = Math.abs(parseInt(k, 10) - target);
    if (d < bestD) { bestD = d; best = bucket[k]; }
  }
  return best;
};

const runsOf = (text) => {
  const n = (text.characters || "").length;
  const out = [];
  const rec = (a, b) => {
    if (a >= b) return;
    const r = text.getRange(a, b);
    const fid = String(r.fontId ?? "");
    const mixed = fid === "mixed" || fid === "" || fid === "null";
    if (!mixed || b - a === 1) {
      out.push({ a, b, fontId: fid, weight: String(r.fontWeight ?? ""), family: String(r.fontFamily ?? "") });
      return;
    }
    const m = Math.floor((a + b) / 2);
    rec(a, m); rec(m, b);
  };
  rec(0, n);
  return out;
};

const stats = { pages: 0, texts: 0, runs: 0, changed: 0, skipped: {}, noCustom: {} };
const walk = (shape, ctx) => {
  if (!shape) return;
  if (shape.type === "text") {
    stats.texts++;
    for (const run of runsOf(shape)) {
      stats.runs++;
      if (!/^gfont-/.test(run.fontId)) continue;
      const fam = run.family.toLowerCase().trim();
      if (!FAMILIES[fam]) { stats.skipped[run.fontId] = (stats.skipped[run.fontId] || 0) + 1; continue; }
      const hit = nearest(fam, run.weight);
      if (!hit) { stats.noCustom[run.fontId] = (stats.noCustom[run.fontId] || 0) + 1; continue; }
      hit.font.applyToRange(shape.getRange(run.a, run.b), hit.variant);
      stats.changed++;
    }
  }
  for (const ch of (shape.children || [])) walk(ch, ctx);
};

for (const page of (penpot.currentFile?.pages || [])) {
  stats.pages++;
  for (const ch of (page.children || [])) walk(ch, {});
}

return stats;
