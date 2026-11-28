// Dry-run: что загрузилось и как это соотносится с gfont-id в макете
const WANT = ["jetbrains mono","inter tight","inter","ibm plex mono","azeret mono",
              "chakra petch","space grotesk","silkscreen","unbounded","oxanium"];
const all = penpot.fonts.all || [];
const custom = all.filter(f => !/^gfont-/.test(f.fontId));
const mine = custom.filter(f => WANT.includes(String(f.fontFamily || f.name).toLowerCase()));
const others = custom.filter(f => !mine.includes(f)).map(f => f.name).slice(0, 40);

const used = {};
const walk = (s) => {
  if (!s) return;
  if (s.type === "text") {
    const fid = s.fontId, w = s.fontWeight;
    const k = fid + " @ " + w;
    used[k] = (used[k] || 0) + 1;
  }
  (s.children || []).forEach(walk);
};
(penpot.currentFile?.pages || []).forEach(p => (p.children || []).forEach(walk));

return {
  totalFonts: all.length,
  customCount: custom.length,
  matched: mine.map(f => ({
    name: f.name,
    fontId: f.fontId,
    family: f.fontFamily,
    variants: (f.variants || []).map(v => v.fontVariantId + " w" + v.fontWeight + " " + v.fontStyle),
  })),
  customOtherFamilies: others,
  usedInFile: used,
};
