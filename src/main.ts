import { Channel } from "mygo-runtime";
import { Card, events, type Library, type LogicalClip, type Photo, type ScanProgress, type Status, type TrashResult, type Volume } from "./mygo";
import { closeMenu, initExport, isExportMenuOpen, openExportMenu } from "./export";
import { initImport, isImportSheetOpen, openFormatSheet, openImportSheet } from "./import";
import { Lightbox } from "./lightbox";
import { Player } from "./player";
import {
  $,
  dayKey,
  el,
  formatClock,
  formatDay,
  formatDuration,
  formatRecordNo,
  formatSize,
  releaseVideo,
  store,
} from "./util";

type Tab = "videos" | "photos";
type SortKey = "time" | "record";

const state = {
  status: null as Status | null,
  volumes: [] as Volume[],
  recentDirs: store.get<string[]>("recentDirs", []),
  dir: store.get<string>("dir", ""),
  lib: null as Library | null,
  scanning: false,
  scanError: "",
  tab: store.get<Tab>("tab", "videos"),
  sort: store.get<SortKey>("sort", "time"),
  desc: store.get<boolean>("desc", true),
  scanSeq: 0,
  /** IDs of the selected clips or photos of the current tab. */
  selected: new Set<string>(),
  /** Where a shift-click range starts. */
  anchor: "",
  /** A trash or undo call is running. */
  busy: false,
};

const grid = $("#grid");
const sourceSelect = $<HTMLSelectElement>("#source");
const sortSelect = $<HTMLSelectElement>("#sort");
const orderBtn = $("#order");

let player: Player;
let lightbox: Lightbox;

// ---------- media URLs ----------

const thumbURL = (id: string) => `${state.status!.mediaBase}thumb/${id}`;
const mediaURL = (id: string, lrf = false) => `${state.status!.mediaBase}media/${id}${lrf ? "?q=lrf" : ""}`;

// ---------- sources ----------

function renderSources() {
  sourceSelect.replaceChildren();
  const add = (label: string, value: string, group?: HTMLOptGroupElement) => {
    const o = el("option", undefined, label);
    o.value = value;
    (group ?? sourceSelect).append(o);
  };
  if (state.volumes.length) {
    const g = el("optgroup");
    g.label = "SD 卡 / 外置卷";
    for (const v of state.volumes) add(v.name, v.path, g);
    sourceSelect.append(g);
  }
  const volumePaths = new Set(state.volumes.map((v) => v.path));
  const recents = state.recentDirs.filter((d) => !volumePaths.has(d));
  if (recents.length) {
    const g = el("optgroup");
    g.label = "最近的目录";
    for (const d of recents) add(d.split("/").filter(Boolean).slice(-2).join("/"), d, g);
    sourceSelect.append(g);
  }
  if (state.dir && !volumePaths.has(state.dir) && !recents.includes(state.dir)) add(state.dir, state.dir);
  if (!sourceSelect.options.length) {
    add("未检测到 SD 卡", "");
    sourceSelect.disabled = true;
  } else {
    sourceSelect.disabled = false;
  }
  sourceSelect.value = state.dir;
  $("#import").hidden = $("#erase").hidden = !state.volumes.length;
}

async function refreshVolumes() {
  state.volumes = await Card.volumes();
  renderSources();
  void updateImportButton();
}

let importCheck = 0;

/**
 * Highlights the import button while the card it imports (the one being
 * viewed, or else the first) has footage not yet on the computer, and shows
 * "导入完成" once all of it was imported and checked.
 */
async function updateImportButton() {
  const mine = ++importCheck;
  const volume = state.volumes.find((v) => v.path === state.dir) ?? state.volumes[0];
  let done = false;
  if (volume) {
    try {
      const dest = store.get<string>("importDir", "") || (await Card.defaultImportDir());
      const plan = await Card.planImport(volume.path, dest);
      done = plan.total.files > 0 && plan.new.files + plan.unchecked.files === 0;
    } catch {
      done = false; // the folder is out of reach: offer the import
    }
  }
  if (mine !== importCheck) return;
  const btn = $("#import");
  btn.classList.toggle("done", done);
  btn.classList.toggle("primary", !done);
  btn.querySelector("span")!.textContent = done ? "导入完成" : "导入到电脑…";
  btn.title = done
    ? `「${volume!.name}」上的素材都已导入到电脑并核对过。点击可再次核对 (⌘I)`
    : "把存储卡上的素材复制到电脑并核对 (⌘I)";
}

function rememberDir(dir: string) {
  state.recentDirs = [dir, ...state.recentDirs.filter((d) => d !== dir)].slice(0, 6);
  store.set("recentDirs", state.recentDirs);
}

async function selectDir(dir: string) {
  state.dir = dir;
  store.set("dir", dir);
  renderSources();
  void updateImportButton();
  await scan();
}

// ---------- scanning ----------

async function scan() {
  const dir = state.dir;
  if (!dir || !state.status?.ready) {
    state.lib = null;
    render();
    return;
  }
  const seq = ++state.scanSeq;
  state.scanning = true;
  state.scanError = "";
  const progress = $("#progress");
  const bar = $(".progress-bar div");
  const label = $("#progress span");
  progress.hidden = false;
  bar.style.width = "0";
  label.textContent = "正在扫描文件…";
  render();

  const ch = new Channel<ScanProgress>((p) => {
    if (seq !== state.scanSeq) return;
    bar.style.width = `${(p.done / Math.max(1, p.total)) * 100}%`;
    label.textContent = `正在读取视频信息 ${p.done} / ${p.total}`;
  });
  try {
    const lib = await Card.scan(dir, ch);
    if (seq !== state.scanSeq) return;
    state.lib = lib;
  } catch (e) {
    if (seq !== state.scanSeq) return;
    state.lib = null;
    state.scanError = e instanceof Error ? e.message : String(e);
  } finally {
    if (seq === state.scanSeq) {
      state.scanning = false;
      progress.hidden = true;
    }
  }
  render();
}

// ---------- rendering ----------

function renderBanner() {
  const banner = $("#banner");
  banner.replaceChildren();
  const s = state.status;
  if (s && !s.ready) {
    const missing = [!s.ffmpeg && "ffmpeg", !s.ffprobe && "ffprobe"].filter(Boolean).join(" 和 ");
    banner.innerHTML = `未找到 ${missing}。请在终端执行 <code>brew install ffmpeg</code> 后重新打开应用。`;
  } else if (state.scanError) {
    banner.textContent = `扫描失败：${state.scanError}`;
  } else if (state.lib?.warnings.length) {
    banner.append(`扫描时有 ${state.lib.warnings.length} 条提示（部分文件可能无法读取或分段缺失）`);
    const details = el("details");
    details.append(el("summary", undefined, "查看详情"));
    for (const w of state.lib.warnings) details.append(el("div", undefined, w));
    banner.append(details);
  }
  banner.hidden = !banner.childNodes.length;
}

function sorted<T>(items: T[], time: (x: T) => number, rec: (x: T) => number): T[] {
  const dir = state.desc ? -1 : 1;
  return [...items].sort((a, b) => {
    const primary = state.sort === "time" ? time(a) - time(b) : rec(a) - rec(b);
    const secondary = state.sort === "time" ? rec(a) - rec(b) : time(a) - time(b);
    return dir * (primary || secondary);
  });
}

/** Splits items into day sections when sorting by time, else one section. */
function sections<T>(items: T[], time: (x: T) => number): { title: string; count: number; items: T[] }[] {
  if (state.sort !== "time") return [{ title: "", count: items.length, items }];
  const out: { title: string; count: number; items: T[] }[] = [];
  let key = "";
  for (const it of items) {
    const k = dayKey(time(it));
    if (k !== key) {
      key = k;
      out.push({ title: formatDay(time(it)), count: 0, items: [] });
    }
    const s = out[out.length - 1]!;
    s.items.push(it);
    s.count++;
  }
  return out;
}

function emptyState(text: string) {
  const d = el("div", "empty");
  d.innerText = text;
  grid.replaceChildren(d);
}

function render() {
  pruneSelection();
  renderBanner();
  document.querySelectorAll<HTMLButtonElement>(".tabs button").forEach((b) => {
    b.classList.toggle("active", b.dataset.tab === state.tab);
    b.setAttribute("aria-selected", String(b.dataset.tab === state.tab));
  });
  sortSelect.value = state.sort;
  orderBtn.classList.toggle("asc", !state.desc);
  const lib = state.lib;
  $("#count-videos").textContent = lib ? String(lib.clips.length) : "";
  $("#count-photos").textContent = lib ? String(lib.photos.length) : "";

  if (!state.status?.ready) emptyState("需要 ffmpeg 才能读取视频");
  else if (!state.dir) emptyState("插入 DJI 相机的 SD 卡\n或点击「选择目录…」打开素材文件夹");
  else if (!lib) emptyState(state.scanning ? "" : "无法读取该目录");
  else if (state.tab === "videos") renderClips(lib.clips);
  else renderPhotos(lib.photos);
  renderSelection();
}

/** The clips in the order the grid shows them. */
function visibleClips(): LogicalClip[] {
  return state.lib ? sorted(state.lib.clips, (c) => c.startTime, (c) => c.recordNo) : [];
}

/** The photos in the order the grid shows them. */
function visiblePhotos(): Photo[] {
  return state.lib ? sorted(state.lib.photos, (p) => p.takenTime, (p) => p.recordNo) : [];
}

/** IDs of the current tab's items, in the order shown. */
function visibleIds(): string[] {
  return state.tab === "videos" ? visibleClips().map((c) => c.id) : visiblePhotos().map((p) => p.id);
}

function renderClips(clips: LogicalClip[]) {
  if (!clips.length) return emptyState(state.scanning ? "" : "这里没有视频");
  const list = visibleClips();
  const frag = document.createDocumentFragment();
  for (const sec of sections(list, (c) => c.startTime)) {
    if (sec.title) {
      const h = el("h2", "day-header", sec.title);
      h.append(el("span", undefined, `${sec.count} 个视频`));
      frag.append(h);
    }
    const g = el("div", "grid");
    for (const c of sec.items) g.append(clipCard(c));
    frag.append(g);
  }
  grid.replaceChildren(frag);
}

function clipCard(c: LogicalClip): HTMLElement {
  const card = el("div", "card");
  card.tabIndex = 0;
  card.title = `${c.segments.map((s) => s.fileName).join("\n")}\n${formatSize(c.totalSize)}`;
  card.append(thumbImg(c.id));
  if (c.segments.length > 1) card.append(el("div", "badge", `${c.segments.length} 段`));
  const overlay = el("div", "overlay");
  const when = el("span", "when", state.sort === "time" ? formatClock(c.startTime) : c.title.slice(0, 16));
  if (c.recordNo) when.append(el("span", "rec", formatRecordNo(c.recordNo)));
  overlay.append(when, el("span", "dur", formatDuration(c.totalDuration)));
  card.append(overlay);

  // Hover preview: the first segment's proxy, muted, after 300 ms.
  const first = c.segments[0];
  if (first?.lrfPath) {
    let timer = 0;
    let preview: HTMLVideoElement | null = null;
    card.addEventListener("mouseenter", () => {
      timer = window.setTimeout(() => {
        preview = el("video");
        preview.muted = true;
        preview.loop = true;
        preview.playsInline = true;
        preview.autoplay = true;
        preview.src = mediaURL(first.id, true);
        card.insertBefore(preview, overlay);
      }, 300);
    });
    card.addEventListener("mouseleave", () => {
      clearTimeout(timer);
      if (preview) {
        releaseVideo(preview);
        preview.remove();
        preview = null;
      }
    });
  }
  const open = () => {
    card.dispatchEvent(new MouseEvent("mouseleave"));
    player.open(c);
  };
  wireCard(card, c.id, open);
  return card;
}

/**
 * Makes a card selectable: its check mark, ⌘-click and shift-click select;
 * a plain click opens it, or toggles it while something is selected.
 */
function wireCard(card: HTMLElement, id: string, open: () => void) {
  card.dataset.id = id;
  const check = el("button", "check");
  check.tabIndex = -1;
  check.title = "选择";
  check.setAttribute("aria-label", "选择");
  check.innerHTML = '<svg viewBox="0 0 24 24"><path d="M5 12l5 5 9-10" /></svg>';
  check.addEventListener("click", (e) => {
    e.stopPropagation();
    if (e.shiftKey) selectRange(id);
    else toggleSelected(id);
  });
  card.prepend(check);
  card.addEventListener("click", (e) => {
    if (e.shiftKey) selectRange(id);
    else if (e.metaKey || e.ctrlKey || state.selected.size) toggleSelected(id);
    else open();
  });
  card.addEventListener("keydown", (e) => {
    // The card behind an open viewer keeps focus; its keys belong to the viewer.
    if (player.isOpen || lightbox.isOpen) return;
    if (e.key === "Enter") open();
    else if (e.key === " ") {
      e.preventDefault();
      toggleSelected(id);
    }
  });
}

function thumbImg(id: string): HTMLImageElement {
  const img = el("img");
  img.loading = "lazy";
  img.decoding = "async";
  img.alt = "";
  img.addEventListener("load", () => img.classList.add("loaded"));
  // Broken or unreadable media gets a placeholder instead of an empty tile.
  img.addEventListener("error", () => {
    const ph = el("div", "thumb-missing");
    ph.innerHTML = '<svg viewBox="0 0 24 24"><rect x="3" y="5" width="18" height="14" rx="2" /><path d="M3 15l5-5 4 4 3-3 6 6M4 4l16 16" /></svg>';
    ph.append(el("span", undefined, "无法生成预览"));
    img.replaceWith(ph);
  });
  img.src = thumbURL(id);
  return img;
}

function renderPhotos(photos: Photo[]) {
  if (!photos.length) return emptyState(state.scanning ? "" : "这里没有照片");
  const list = visiblePhotos();
  const frag = document.createDocumentFragment();
  for (const sec of sections(list, (p) => p.takenTime)) {
    if (sec.title) {
      const h = el("h2", "day-header", sec.title);
      h.append(el("span", undefined, `${sec.count} 张照片`));
      frag.append(h);
    }
    const g = el("div", "grid photos");
    for (const p of sec.items) {
      const card = el("div", "card");
      card.tabIndex = 0;
      card.title = p.fileName;
      card.append(thumbImg(p.id));
      if (p.rawPath) card.append(el("div", "badge", "RAW"));
      const overlay = el("div", "overlay");
      const when = el("span", "when", state.sort === "time" ? formatClock(p.takenTime) : p.title.slice(0, 16));
      if (p.recordNo) when.append(el("span", "rec", formatRecordNo(p.recordNo)));
      overlay.append(when);
      card.append(overlay);
      const open = () => lightbox.open(list, list.indexOf(p));
      wireCard(card, p.id, open);
      g.append(card);
    }
    frag.append(g);
  }
  grid.replaceChildren(frag);
}

// ---------- photo viewer: see lightbox.ts ----------

// ---------- selection ----------

function pruneSelection() {
  if (!state.selected.size) return;
  const ids = new Set(state.lib ? visibleIds() : []);
  for (const id of state.selected) if (!ids.has(id)) state.selected.delete(id);
}

function toggleSelected(id: string) {
  if (state.selected.has(id)) state.selected.delete(id);
  else state.selected.add(id);
  state.anchor = id;
  renderSelection();
}

/** Selects every item from the anchor to id, as shift-click does. */
function selectRange(id: string) {
  const ids = visibleIds();
  const a = ids.indexOf(state.anchor);
  const b = ids.indexOf(id);
  if (a < 0 || b < 0) return toggleSelected(id);
  for (const x of ids.slice(Math.min(a, b), Math.max(a, b) + 1)) state.selected.add(x);
  renderSelection();
}

function selectAll() {
  for (const id of visibleIds()) state.selected.add(id);
  renderSelection();
}

function clearSelection() {
  state.selected.clear();
  state.anchor = "";
  renderSelection();
}

/** Updates the cards' check marks, busy buttons and the selection bar in place. */
function renderSelection() {
  $<HTMLButtonElement>("#p-trash").disabled = state.busy;
  $<HTMLButtonElement>("#lb-trash").disabled = state.busy;
  const n = state.selected.size;
  grid.classList.toggle("selecting", n > 0);
  grid.querySelectorAll<HTMLElement>(".card").forEach((card) => {
    card.classList.toggle("selected", state.selected.has(card.dataset.id!));
  });
  const bar = $("#selbar");
  bar.hidden = n === 0;
  if (!n) return;
  let size = 0;
  if (state.tab === "videos") for (const c of state.lib?.clips ?? []) size += state.selected.has(c.id) ? c.totalSize : 0;
  else for (const p of state.lib?.photos ?? []) size += state.selected.has(p.id) ? p.size : 0;
  const count = $("#sel-count");
  count.textContent = `已选择 ${n} ${state.tab === "videos" ? "个视频" : "张照片"}`;
  count.append(el("small", undefined, formatSize(size)));
  $<HTMLInputElement>("#sel-confirm").checked = !store.get<boolean>("skipConfirm", false);
  $<HTMLButtonElement>("#sel-trash").disabled = state.busy;
  $("#sel-export").hidden = state.tab !== "videos";
}

// ---------- deletion ----------

let toastTimer = 0;

let toastAction: (() => void) | null = null;

function toast(text: string, opts: { undo?: boolean; error?: boolean; action?: { label: string; run: () => void } } = {}) {
  const t = $("#toast");
  t.querySelector("span")!.textContent = text;
  const btn = t.querySelector("button")!;
  const action = opts.action ?? (opts.undo ? { label: "撤销 (⌘Z)", run: () => void undo() } : null);
  toastAction = action?.run ?? null;
  btn.hidden = !action;
  btn.textContent = action?.label ?? "";
  t.classList.toggle("error", !!opts.error);
  t.hidden = false;
  clearTimeout(toastTimer);
  toastTimer = window.setTimeout(() => (t.hidden = true), opts.error ? 10000 : 6000);
}

function describe(res: TrashResult): string {
  const parts: string[] = [];
  if (res.removed.length) parts.push(`已将 ${res.removed.length} 项移到废纸篓（${formatSize(res.freed)}）`);
  if (res.failed.length) parts.push(`${res.failed.length} 项未能删除：${res.failed.join("；")}`);
  return parts.join("；") || "没有可删除的文件";
}

/**
 * Moves clips or photos to the trash, with all their files, after the
 * confirmation unless the user turned it off. Returns whether any went.
 */
async function trashItems(ids: string[]): Promise<boolean> {
  if (!ids.length || state.busy) return false;
  state.busy = true;
  renderSelection();
  try {
    const res = await Card.trash(ids, !store.get<boolean>("skipConfirm", false));
    if (res.canceled) return false;
    if (res.dontAskAgain) store.set("skipConfirm", true);
    if (res.library) state.lib = res.library;
    for (const id of res.removed) state.selected.delete(id);
    toast(describe(res), { undo: res.removed.length > 0, error: res.failed.length > 0 });
    render();
    return res.removed.length > 0;
  } catch (e) {
    toast(`删除失败：${e instanceof Error ? e.message : String(e)}`, { error: true });
    return false;
  } finally {
    state.busy = false;
    renderSelection();
  }
}

/** Deletes the clip being played and moves on to the next one. */
async function trashPlayingClip() {
  const c = player.current;
  if (!c) return;
  const wasPlaying = player.pause();
  const index = visibleClips().findIndex((x) => x.id === c.id);
  const removed = await trashItems([c.id]);
  if (player.current?.id !== c.id) return;
  if (!removed) {
    if (wasPlaying) player.play();
    return;
  }
  const list = visibleClips();
  const next = list[Math.min(index, list.length - 1)];
  if (next) player.open(next);
  else player.close();
}

/** Deletes the photo shown and moves on to the next one. */
async function trashShownPhoto() {
  const p = lightbox.current;
  if (!p) return;
  const index = visiblePhotos().findIndex((x) => x.id === p.id);
  if (!(await trashItems([p.id])) || lightbox.current?.id !== p.id) return;
  lightbox.replace(visiblePhotos(), index);
}

/** Deletes the selection, or else the focused card. */
async function trashFromGrid() {
  let ids = [...state.selected];
  if (!ids.length) {
    const focused = document.activeElement instanceof HTMLElement ? document.activeElement.closest<HTMLElement>(".card") : null;
    if (focused?.dataset.id) ids = [focused.dataset.id];
  }
  // Keep keyboard focus near where the deleted cards were.
  const visible = visibleIds();
  const first = Math.min(...ids.map((id) => visible.indexOf(id)).filter((i) => i >= 0));
  if (!(await trashItems(ids))) return;
  const after = visibleIds();
  const next = after[Math.min(first, after.length - 1)];
  if (next) grid.querySelector<HTMLElement>(`.card[data-id="${next}"]`)?.focus({ preventScroll: true });
}

async function undo() {
  if (state.busy) return;
  state.busy = true;
  renderSelection();
  try {
    const res = await Card.undo();
    if (!res.restored && !res.problem) return toast("没有可以撤销的删除");
    if (res.library) {
      state.lib = res.library;
      render();
      if (lightbox.isOpen) {
        const cur = lightbox.current;
        const photos = visiblePhotos();
        const idx = cur ? photos.findIndex((p) => p.id === cur.id) : 0;
        lightbox.replace(photos, idx >= 0 ? idx : 0);
      }
    }
    const more = res.canUndo;
    if (res.problem) toast(`已恢复 ${res.restored} 项，部分文件未能恢复：${res.problem}`, { error: true, undo: more });
    else toast(`已从废纸篓恢复 ${res.restored} 项`, { undo: more });
  } catch (e) {
    toast(`撤销失败：${e instanceof Error ? e.message : String(e)}`, { error: true });
  } finally {
    state.busy = false;
    renderSelection();
  }
}

// ---------- wiring ----------

sourceSelect.addEventListener("change", () => void selectDir(sourceSelect.value));
$("#choose").addEventListener("click", async () => {
  const dir = await Card.chooseDirectory();
  if (!dir) return;
  rememberDir(dir);
  await selectDir(dir);
});
$("#import").addEventListener("click", () => void importCard());
$("#erase").addEventListener("click", () => void formatCard());
$("#rescan").addEventListener("click", async () => {
  await refreshVolumes();
  if (!state.dir && state.volumes.length) state.dir = state.volumes[0]!.path;
  renderSources();
  await scan();
});
document.querySelectorAll<HTMLButtonElement>(".tabs button").forEach((b) =>
  b.addEventListener("click", () => {
    state.tab = b.dataset.tab as Tab;
    store.set("tab", state.tab);
    state.selected.clear();
    state.anchor = "";
    grid.scrollTop = 0;
    render();
  }),
);
sortSelect.addEventListener("change", () => {
  state.sort = sortSelect.value as SortKey;
  store.set("sort", state.sort);
  render();
});
orderBtn.addEventListener("click", () => {
  state.desc = !state.desc;
  store.set("desc", state.desc);
  render();
});

$("#sel-all").addEventListener("click", selectAll);
$("#sel-clear").addEventListener("click", clearSelection);
$("#sel-trash").addEventListener("click", () => void trashFromGrid());
$<HTMLInputElement>("#sel-confirm").addEventListener("change", (e) => {
  const confirm = (e.target as HTMLInputElement).checked;
  store.set("skipConfirm", !confirm);
  void Card.setConfirmTrash(confirm);
});
$("#p-trash").addEventListener("click", () => void trashPlayingClip());
$("#lb-trash").addEventListener("click", () => void trashShownPhoto());
$("#toast button").addEventListener("click", () => {
  const run = toastAction;
  $("#toast").hidden = true;
  run?.();
});
$("#p-export").addEventListener("click", (e) => {
  const c = player.current;
  if (c) openExportMenu(e.currentTarget as HTMLElement, [c], player.range);
});
$("#sel-export").addEventListener("click", (e) => exportSelection(e.currentTarget as HTMLElement));

/** Exports the selected clips, or the one being played. */
function exportCurrent() {
  if (player?.isOpen) {
    const c = player.current;
    if (c) openExportMenu($("#p-export"), [c], player.range);
  } else if (state.tab === "videos") exportSelection($("#sel-export"));
}

function exportSelection(anchor: HTMLElement) {
  const ids = state.selected;
  const clips = visibleClips().filter((c) => ids.has(c.id));
  if (!clips.length) {
    const focused = document.activeElement instanceof HTMLElement ? document.activeElement.closest<HTMLElement>(".card") : null;
    const c = visibleClips().find((x) => x.id === focused?.dataset.id);
    if (c) clips.push(c);
  }
  if (clips.length) openExportMenu(anchor.offsetParent ? anchor : focusedCardOr(anchor), clips);
}

/** The focused card, to anchor the menu when the selection bar is hidden. */
function focusedCardOr(fallback: HTMLElement): HTMLElement {
  return document.activeElement instanceof HTMLElement && document.activeElement.closest(".card") ? document.activeElement : fallback;
}

/** Imports the card being viewed, or else the first one there is. */
async function importCard() {
  await refreshVolumes();
  await openImportSheet(
    state.volumes,
    state.volumes.find((v) => v.path === state.dir),
  );
}

/** Formats the card being viewed, or else the first one there is. */
async function formatCard() {
  await refreshVolumes();
  await openFormatSheet(
    state.volumes,
    state.volumes.find((v) => v.path === state.dir),
  );
}

/** Whether dir is on the card whose DCIM folder is volume. */
const onCard = (dir: string, volume: Volume) => {
  const mount = volume.path.replace(/\/DCIM$/, "");
  return dir === mount || dir.startsWith(`${mount}/`);
};

function trashCurrent() {
  if (player?.isOpen) void trashPlayingClip();
  else if (lightbox?.isOpen) void trashShownPhoto();
  else void trashFromGrid();
}

events.cardAction.on((action) => {
  if (isImportSheetOpen()) return;
  if (action === "import") return void importCard();
  if (action === "format") return void formatCard();
  if (action === "undo") void undo();
  else if (action === "trash") trashCurrent();
  else if (action === "selectAll" && !player?.isOpen && !lightbox?.isOpen) selectAll();
});
events.cardConfirmTrash.on((confirm) => {
  store.set("skipConfirm", !confirm);
  renderSelection();
});

document.addEventListener(
  "keydown",
  (e) => {
    if (e.target instanceof HTMLSelectElement || e.target instanceof HTMLInputElement) return;
    if (isImportSheetOpen()) return; // the sheet has its own keys
    const mod = e.metaKey || e.ctrlKey;
    const key = e.key.toLowerCase();
    // The export menu takes Escape and arrow keys while it is open.
    if (isExportMenuOpen()) {
      if (e.key === "Escape") {
        e.preventDefault();
        closeMenu();
      } else if (e.key === "ArrowDown" || e.key === "ArrowUp") {
        e.preventDefault();
        const items = [...document.querySelectorAll<HTMLButtonElement>("#export-menu .menu-item")];
        const i = items.indexOf(document.activeElement as HTMLButtonElement);
        items[(i + (e.key === "ArrowDown" ? 1 : items.length - 1)) % items.length]?.focus();
      } else if (e.key === "Enter" || e.key === " ") {
        // The focused item's own click handles it.
      } else if (!mod) e.preventDefault();
      if (!mod) return;
    }
    if (mod && !e.shiftKey && !e.altKey && key === "e") {
      e.preventDefault();
      exportCurrent();
      return;
    }
    // ⌘Z takes back the latest deletion, wherever the user is.
    if (mod && !e.shiftKey && !e.altKey && key === "z") {
      e.preventDefault();
      void undo();
      return;
    }
    // ⌘⌫ as in Finder, or the forward Delete key.
    const del = (mod && key === "backspace") || (!mod && !e.altKey && key === "delete");
    if (player?.isOpen) {
      if (del) {
        e.preventDefault();
        void trashPlayingClip();
      } else if (!mod && !e.altKey) player.handleKey(e);
      return;
    }
    if (lightbox?.isOpen) {
      if (del) {
        e.preventDefault();
        void trashShownPhoto();
      } else if (!mod && !e.altKey) lightbox.handleKey(e);
      return;
    }
    if (del) {
      e.preventDefault();
      void trashFromGrid();
    } else if (mod && key === "a") {
      e.preventDefault();
      selectAll();
    } else if (e.key === "Escape" && state.selected.size) {
      e.preventDefault();
      clearSelection();
    }
  },
  true,
);

// A card inserted while the app is open shows up when it comes back to front.
window.addEventListener("focus", () => {
  if (state.status) void refreshVolumes();
});

async function init() {
  state.status = await Card.status();
  void Card.setConfirmTrash(!store.get<boolean>("skipConfirm", false));
  player = new Player({
    mediaBase: state.status.mediaBase,
    // Back in the grid, the keyboard stays on the clip just watched.
    onClose: (last) => {
      if (last) grid.querySelector<HTMLElement>(`.card[data-id="${last.id}"]`)?.focus();
    },
    neighbor: (clip, dir) => {
      const list = visibleClips();
      const i = list.findIndex((c) => c.id === clip.id);
      return i < 0 ? null : (list[i + dir] ?? null);
    },
  });
  events.cardFullscreen.on((on) => player.setFullScreenState(on));
  void Card.isFullScreen().then((on) => player.setFullScreenState(on));
  if (import.meta.env.DEV) Object.assign(window, { __player: player });
  lightbox = new Lightbox(mediaURL);
  void initExport({ toast });
  initImport({
    toast,
    open: (dir) => {
      rememberDir(dir);
      if (player.isOpen) player.close();
      if (lightbox.isOpen) lightbox.close();
      void selectDir(dir);
    },
    imported: (dir) => {
      void updateImportButton();
      if (state.dir === dir || state.dir.startsWith(`${dir}/`)) void scan();
    },
    release: (volume) => {
      if (!onCard(state.dir, volume)) return;
      if (player.isOpen) player.close();
      if (lightbox.isOpen) lightbox.close();
      state.scanSeq++; // a scan of the card still running is dropped
      state.scanning = false;
      $("#progress").hidden = true;
      state.lib = null;
      render();
    },
    formatted: async (volume) => {
      await refreshVolumes();
      if (!onCard(state.dir, volume) || state.volumes.some((v) => v.path === state.dir)) return;
      // The card has nothing to show any more.
      state.dir = state.volumes[0]?.path ?? "";
      store.set("dir", state.dir);
      renderSources();
      await scan();
    },
  });
  await refreshVolumes();
  const known = new Set([...state.volumes.map((v) => v.path), ...state.recentDirs]);
  if (!state.dir || !known.has(state.dir)) state.dir = state.volumes[0]?.path ?? "";
  renderSources();
  render();
  await scan();
}

void init();
