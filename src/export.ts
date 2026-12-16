import { Channel } from "mygo-runtime";
import { Card, type Estimate, type ExportProgress, type LogicalClip, type Options, type Preset } from "./mygo";
import { $, el, formatSize, store } from "./util";

export interface ExportHooks {
  /** Shows a message, with a button when action is given. */
  toast: (text: string, opts?: { error?: boolean; action?: { label: string; run: () => void } }) => void;
}

let presets: Preset[] = [];
let running = false;
let hooks: ExportHooks;

const menu = $("#export-menu");
const panel = $("#export-panel");

/** The short side of a clip's picture (720 for 1280×720), or null when unknown. */
const shortSide = (c: LogicalClip) => (c.video?.width && c.video.height ? Math.min(c.video.width, c.video.height) : null);

const isHDR = (c: LogicalClip) => c.video?.transfer === "arib-std-b67" || c.video?.transfer === "smpte2084";

export async function initExport(h: ExportHooks) {
  hooks = h;
  presets = await Card.exportPresets();
  $("#export-cancel").addEventListener("click", () => void Card.cancelExport());
  document.addEventListener("pointerdown", (e) => {
    if (!menu.hidden && !menu.contains(e.target as Node)) closeMenu();
  });
  window.addEventListener("resize", closeMenu);
}

export const isExportMenuOpen = () => !menu.hidden;
export const isExporting = () => running;

export function closeMenu() {
  menu.hidden = true;
}

/**
 * Opens the format menu next to anchor; choosing a format exports the
 * clips. While an export runs, the panel shows its progress instead.
 */
/** A part of a clip, in seconds on its timeline. */
export interface Range {
  start: number;
  end: number;
}

const clock = (sec: number) => {
  const s = Math.floor(sec);
  const h = Math.floor(s / 3600);
  const mm = String(Math.floor((s % 3600) / 60)).padStart(h ? 2 : 1, "0");
  return `${h ? `${h}:` : ""}${mm}:${String(s % 60).padStart(2, "0")}`;
};

/** "0:12 – 0:45（0:33）" */
export const describeRange = (r: Range) => `${clock(r.start)} – ${clock(r.end)}（${clock(r.end - r.start)}）`;

/** "4.8:1": how many times smaller size is than source. */
const ratio = (source: number, size: number) => `${(source / size).toFixed(1)}:1`;

/** What a format does to the size, under its name in the menu. */
function describeEstimate(e: Estimate): string {
  if (!e.max) return "压缩比 1:1，与原片差不多大";
  // Footage of a low bitrate can come out no smaller than it was.
  if (e.size >= e.source) return "原片码率较低，导出后可能不会变小";
  return `压缩比至少 ${ratio(e.source, e.size)}，不超过原片的 ${Math.ceil((e.size / e.source) * 100)}%`;
}

export function openExportMenu(anchor: HTMLElement, clips: LogicalClip[], range?: Range | null) {
  if (!clips.length) return;
  if (running) {
    hooks.toast("正在导出，请等它完成或取消后再试");
    return;
  }
  const hdr = clips.some(isHDR);
  const heading = clips.length > 1 ? `导出 ${clips.length} 个视频` : "导出视频";
  const title = el("div", "menu-title", heading);
  menu.replaceChildren(title);

  // A part marked in the player: export only that, unless unticked.
  let onlyRange: HTMLInputElement | null = null;
  if (range && clips.length === 1) {
    const row = el("label", "menu-option");
    onlyRange = el("input");
    onlyRange.type = "checkbox";
    onlyRange.checked = true;
    const text = el("span");
    text.append(el("strong", undefined, `只导出选中片段 ${describeRange(range)}`));
    text.append(el("small", undefined, "不勾选则导出整段视频"));
    row.append(onlyRange, text);
    menu.append(row);
  }

  // Footage above 60 fps: keep its rate for slow motion, or bring it to 60.
  const fastest = Math.max(0, ...clips.map((c) => c.video?.fps ?? 0));
  let keepFps: HTMLInputElement | null = null;
  if (fastest > 60) {
    const row = el("label", "menu-option");
    keepFps = el("input");
    keepFps.type = "checkbox";
    keepFps.checked = store.get<boolean>("keepFrameRate", false);
    keepFps.addEventListener("change", () => store.set("keepFrameRate", keepFps!.checked));
    const text = el("span");
    text.append(el("strong", undefined, `保留 ${Math.round(fastest)}fps`));
    text.append(el("small", undefined, "用于剪辑慢动作；不勾选则导出为 60fps，所有设备都能流畅播放。「原画合并」始终保留原帧率"));
    row.append(keepFps, text);
    menu.append(row);
  }

  const options = (): Options => ({
    keepFrameRate: keepFps?.checked ?? false,
    ...(range && onlyRange?.checked ? range : { start: 0, end: 0 }),
  });
  const sizes = new Map<string, { size: HTMLElement; note: HTMLElement }>();
  let asked = 0;
  const showSizes = async () => {
    const mine = ++asked;
    const estimates = await Card.estimateExport(clips.map((c) => c.id), options()).catch(() => []);
    if (mine !== asked) return; // the options changed meanwhile
    for (const e of estimates) {
      const row = sizes.get(e.presetId);
      if (!row || !e.size || !e.source) continue;
      title.textContent = `${heading} · 原片 ${formatSize(e.source)}`;
      row.size.textContent = `${e.max ? "≤" : "约"} ${formatSize(e.size)}`;
      row.note.textContent = describeEstimate(e);
    }
  };
  onlyRange?.addEventListener("change", () => void showSizes());
  keepFps?.addEventListener("change", () => void showSizes());

  for (const p of presets) {
    // Footage is never enlarged: a size bigger than every clip is no choice.
    const smaller = p.height ? clips.filter((c) => (shortSide(c) ?? Infinity) < p.height).length : 0;
    if (smaller === clips.length) continue;
    const item = el("button", "menu-item");
    const head = el("div", "menu-head");
    const size = el("span", "menu-size");
    head.append(el("strong", undefined, p.label), size);
    // Holds its line while the sizes load, so the menu does not jump.
    const note = el("span", "menu-ratio", "\u00a0");
    sizes.set(p.id, { size, note });
    item.append(head, note);
    let detail = p.detail;
    const warn = hdr && p.id.startsWith("h264");
    if (warn) detail = "HDR (HLG) 素材转成 H.264 后颜色会偏灰，建议选 HEVC";
    else if (range && p.height === 0) detail = `${p.detail}。剪切时起点对齐到关键帧，个别播放器会多显示开头不到 1 秒`;
    else if (smaller) detail = `其中 ${smaller} 个视频小于 ${p.height}p，保持原尺寸`;
    item.append(el("span", warn ? "warn" : undefined, detail));
    item.addEventListener("click", () => {
      closeMenu();
      void run(clips, p, options());
    });
    menu.append(item);
  }
  void showSizes();
  menu.hidden = false;
  // Above the anchor, kept inside the window.
  const r = anchor.getBoundingClientRect();
  const m = menu.getBoundingClientRect();
  const left = Math.max(8, Math.min(window.innerWidth - m.width - 8, r.right - m.width));
  const top = r.top - m.height - 8 >= 8 ? r.top - m.height - 8 : r.bottom + 8;
  menu.style.left = `${left}px`;
  menu.style.top = `${top}px`;
  menu.querySelector<HTMLButtonElement>(".menu-item")?.focus();
}

async function run(clips: LogicalClip[], preset: Preset, opts: Options) {
  running = true;
  const title = $("#export-title");
  const bar = $<HTMLElement>("#export-panel .bar div");
  const pct = $("#export-pct");
  const show = (p: ExportProgress) => {
    panel.hidden = false;
    const which = p.count > 1 ? `（${p.index + 1}/${p.count}）` : "";
    title.textContent = `正在导出 ${p.title}${which}`;
    const overall = (p.index + p.fraction) / p.count;
    bar.style.width = `${overall * 100}%`;
    pct.textContent = `${Math.floor(overall * 100)}%`;
  };
  try {
    const res = await Card.export(
      clips.map((c) => c.id),
      preset.id,
      opts,
      new Channel<ExportProgress>(show),
    );
    const n = res.files.length;
    const reveal = n ? { label: "在 Finder 中显示", run: () => void Card.revealInFinder(res.files[n - 1]!) } : undefined;
    if (res.failed.length) {
      hooks.toast(`${n ? `已导出 ${n} 个视频；` : ""}${res.failed.length} 个导出失败：${res.failed.join("；")}`, { error: true, action: reveal });
    } else if (res.canceled) {
      if (n) hooks.toast(`已取消，之前已导出 ${n} 个视频`, { action: reveal });
      else if (!panel.hidden) hooks.toast("已取消导出");
    } else if (n) {
      const size = !res.size
        ? ""
        : res.size < res.sourceSize
          ? `：${formatSize(res.sourceSize)} → ${formatSize(res.size)}，压缩比 ${ratio(res.sourceSize, res.size)}`
          : `：${formatSize(res.size)}`;
      hooks.toast(`已导出${n > 1 ? ` ${n} 个视频` : ""}（${preset.label}）${size}`, { action: reveal });
    }
  } catch (e) {
    hooks.toast(`导出失败：${e instanceof Error ? e.message : String(e)}`, { error: true });
  } finally {
    running = false;
    panel.hidden = true;
    bar.style.width = "0";
  }
}
