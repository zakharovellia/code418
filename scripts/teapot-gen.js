// code418 teapot mark, v3. Design grid 24x24, y down.
// node teapot-gen.js [scale] > out.svg
//
// v3 changes against v2:
// - Body is a round belly with a narrow neck under the lid. v2 had a flat
//   top and read as a cup.
// - The spout is a tapered gooseneck growing out of the lower left of the body.
//   v2 had a straight blade that looked stuck into the pot.
// - The handle is a filled C shape instead of a stroke, so its weight holds at
//   every scale (Penpot does not scale stroke width when importing SVG with a
//   transform).
// - The lid is lower and lighter. A round knob replaces the square cap.
// - One accent: amber on lid and knob only. It matches "//418" in the wordmark.
//
// The gap between lid and body is 1 unit, so it survives at 23px (~0.95px).

const LIGHT = '#E5E9F0';
const AMBER = '#F59E0B';
const GREY = '#8490A7';

const HANDLE =
  'M17.6 11.9 C21.9 11.4 23.4 14.2 22.9 16.4 C22.4 18.5 20.6 19.5 17.6 19.5 ' +
  'L17.6 17.9 C19.9 17.9 21 17.3 21.3 16.1 C21.7 14.5 20.6 13.2 17.6 13.5 Z';

const SPOUT =
  'M7.8 13.4 C5.8 13.1 4.6 11.7 3.8 9.4 L1.8 10.2 C2.6 13.8 4.5 17 7.6 17.6 Z';

const BODY =
  'M8 10.6 C6.4 11.6 5.6 13.4 5.6 15.2 C5.6 18.2 7.6 20 10.2 20 L14.8 20 ' +
  'C17.4 20 19.4 18.2 19.4 15.2 C19.4 13.4 18.6 11.6 17 10.6 Z';

const LID = 'M8.7 9.6 C8.7 8.4 10.3 7.7 12.5 7.7 C14.7 7.7 16.3 8.4 16.3 9.6 Z';

function svg(scale) {
  const size = 24 * scale;
  return `<svg xmlns="http://www.w3.org/2000/svg" width="${size}" height="${size}" viewBox="0 0 ${size} ${size}">
<g transform="scale(${scale})">
<path d="${HANDLE}" fill="${GREY}"/>
<path d="${SPOUT}" fill="${LIGHT}"/>
<path d="${BODY}" fill="${LIGHT}"/>
<path d="${LID}" fill="${AMBER}"/>
<circle cx="12.5" cy="7" r="1.1" fill="${AMBER}"/>
</g>
</svg>`;
}

const scale = Number(process.argv[2] || 1);
process.stdout.write(svg(scale));
