/** One subtitle of a DJI .SRT file: a frame's camera and GPS telemetry. */
export interface Cue {
  start: number; // seconds into the segment
  end: number;
  text: string; // the raw text, tags removed
}

const TIME = /(\d+):(\d{2}):(\d{2})[,.](\d{1,3})\s*-->\s*(\d+):(\d{2}):(\d{2})[,.](\d{1,3})/;

const secs = (h: string, m: string, s: string, ms: string) => +h * 3600 + +m * 60 + +s + +ms.padEnd(3, "0") / 1000;

/** Parses an .SRT file into cues ordered by start time. */
export function parseSRT(src: string): Cue[] {
  const cues: Cue[] = [];
  for (const block of src.replace(/\r\n?/g, "\n").split(/\n\s*\n/)) {
    const lines = block.split("\n");
    const at = lines.findIndex((l) => TIME.test(l));
    if (at < 0) continue;
    const m = TIME.exec(lines[at]!)!;
    const text = lines
      .slice(at + 1)
      .join("\n")
      .replace(/<[^>]*>/g, "")
      .trim();
    if (!text) continue;
    cues.push({ start: secs(m[1]!, m[2]!, m[3]!, m[4]!), end: secs(m[5]!, m[6]!, m[7]!, m[8]!), text });
  }
  cues.sort((a, b) => a.start - b.start);
  return cues;
}

/** The cue shown at time t, or null. */
export function cueAt(cues: Cue[], t: number): Cue | null {
  let lo = 0;
  let hi = cues.length - 1;
  let found = -1;
  while (lo <= hi) {
    const mid = (lo + hi) >> 1;
    if (cues[mid]!.start <= t) {
      found = mid;
      lo = mid + 1;
    } else hi = mid - 1;
  }
  if (found < 0) return null;
  const c = cues[found]!;
  // DJI writes one cue per frame; allow a little slack between them.
  return t <= c.end + 0.5 ? c : null;
}

const num = (v: string | undefined) => (v == null || v === "" ? NaN : Number(v));
const trim = (n: number, digits: number) => String(Number(n.toFixed(digits)));

/**
 * Turns a DJI telemetry cue into short readable lines, e.g.
 * "2026-07-21 14:50:55" / "ISO 100 · 1/60s · f/1.7 · EV 0 · 5500K · 20mm".
 * Unknown formats are shown as they are.
 */
export function formatCue(text: string): string[] {
  const kv = new Map<string, string>();
  for (const m of text.matchAll(/([a-z_]+)\s*:\s*([^\s,\]]+)/gi)) kv.set(m[1]!.toLowerCase(), m[2]!);
  const known = ["iso", "shutter", "fnum", "ev", "ct", "focal_len", "latitude", "longitude"];
  if (!known.some((k) => kv.has(k))) return text.split("\n").filter(Boolean).slice(0, 4);

  const lines: string[] = [];
  const when = /\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}:\d{2}/.exec(text);
  if (when) lines.push(when[0].replace("T", " "));

  const exposure: string[] = [];
  const iso = num(kv.get("iso"));
  if (Number.isFinite(iso)) exposure.push(`ISO ${trim(iso, 0)}`);
  const shutter = kv.get("shutter");
  if (shutter) exposure.push(`${shutter.replace(/\.0+$/, "")}s`);
  let f = num(kv.get("fnum"));
  if (Number.isFinite(f) && f > 0) {
    if (f >= 50) f /= 100; // some firmware writes f/2.8 as 280
    exposure.push(`f/${trim(f, 1)}`);
  }
  const ev = num(kv.get("ev"));
  if (Number.isFinite(ev)) exposure.push(`EV ${ev > 0 ? "+" : ""}${trim(ev, 1)}`);
  const ct = num(kv.get("ct"));
  if (Number.isFinite(ct) && ct > 0) exposure.push(`${trim(ct, 0)}K`);
  const focal = num(kv.get("focal_len"));
  if (Number.isFinite(focal) && focal > 0) exposure.push(`${trim(focal, 0)}mm`);
  if (exposure.length) lines.push(exposure.join(" · "));

  const lat = num(kv.get("latitude"));
  const lon = num(kv.get("longitude"));
  if (Number.isFinite(lat) && Number.isFinite(lon) && (lat !== 0 || lon !== 0)) {
    const gps = [`${lat.toFixed(5)}, ${lon.toFixed(5)}`];
    const alt = num(kv.get("rel_alt"));
    if (Number.isFinite(alt)) gps.push(`高度 ${trim(alt, 1)} m`);
    lines.push(gps.join(" · "));
  }
  return lines;
}
