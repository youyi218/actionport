import { Channel } from "mygo-runtime";
import { Card, type CardInfo, type Count, type FormatResult, type Plan, type Progress, type Result, type Volume } from "./mygo";
import { $, el, formatSize, store } from "./util";

export interface ImportHooks {
  toast: (text: string, opts?: { error?: boolean }) => void;
  /** Opens the folder footage was imported to. */
  open: (dir: string) => void;
  /** Called when an import into dir ended, however it went. */
  imported: (dir: string) => void;
  /** Stops showing anything from the card, which is about to be formatted. */
  release: (volume: Volume) => void;
  /** Called after the card was formatted or ejected, or formatting failed. */
  formatted: (volume: Volume) => void;
}

let hooks: ImportHooks;
let running = false;
/** A card is being formatted: the sheet stays open until it is done. */
let formatting = false;

const sheet = $<HTMLDialogElement>("#import-sheet");
const panel = $("#import-panel");

export function initImport(h: ImportHooks) {
  hooks = h;
  $("#import-cancel").addEventListener("click", () => void Card.cancelImport());
  sheet.addEventListener("cancel", (e) => {
    if (formatting) e.preventDefault();
  });
}

export const isImportSheetOpen = () => sheet.open;

/** "12 个视频、3 张照片", or the number of files when there are neither. */
function describeCount(c: Count): string {
  const parts: string[] = [];
  if (c.videos) parts.push(`${c.videos} 个视频`);
  if (c.photos) parts.push(`${c.photos} 张照片`);
  return parts.join("、") || `${c.files} 个文件`;
}

const minus = (a: Count, b: Count): Count => ({ videos: a.videos - b.videos, photos: a.photos - b.photos, files: a.files - b.files, size: a.size - b.size });
const plus = (a: Count, b: Count): Count => ({ videos: a.videos + b.videos, photos: a.photos + b.photos, files: a.files + b.files, size: a.size + b.size });

function describeDays(days: string[]): string {
  if (days.length < 2) return days[0] ?? "";
  return `${days[0]} 至 ${days[days.length - 1]}，共 ${days.length} 天`;
}

/** "/Users/me/Movies/DJI 素材" → "~/Movies/DJI 素材" */
const shortPath = (p: string) => p.replace(/^\/Users\/[^/]+/, "~");

function button(label: string, kind: "primary" | "danger" | "" | "ghost", run: (e: MouseEvent) => void): HTMLButtonElement {
  const b = el("button", `btn ${kind}`.trim(), label);
  b.type = "button";
  b.addEventListener("click", run);
  return b;
}

function show(...content: (Node | string)[]) {
  $("#toast").hidden = true; // an earlier message, which the sheet makes stale
  sheet.replaceChildren(...content);
  if (!sheet.open) sheet.showModal();
}

/** Shows what importing one of the cards would copy, and starts it. */
export async function openImportSheet(volumes: Volume[], current?: Volume) {
  if (running) {
    hooks.toast("正在导入，请等它完成或取消后再试");
    return;
  }
  let volume = current ?? volumes[0];
  if (!volume) {
    hooks.toast("没有检测到存储卡，请插入后再试", { error: true });
    return;
  }
  let dest = store.get<string>("importDir", "") || (await Card.defaultImportDir());
  let plan: Plan | null = null;

  const title = el("h2", undefined, "导入到电脑");
  const summary = el("div", "sheet-summary");
  const folder = el("div", "sheet-folder");
  const path = el("strong");
  const free = el("small");
  const text = el("div");
  text.append(path, free);
  const change = button("更改…", "", async () => {
    const picked = await Card.chooseImportDir(dest);
    if (!picked) return;
    dest = picked;
    store.set("importDir", dest);
    void refresh();
  });
  folder.append(text, change);

  const again = el("input");
  again.type = "checkbox";
  again.addEventListener("change", () => update());
  const againRow = el("label", "menu-option");
  const againText = el("span");
  againRow.append(again, againText);

  const note = el("p", "sheet-note", "只读取存储卡，不会修改或删除卡上的文件。");
  const start = button("开始导入", "primary", () => {
    sheet.close();
    void run(volumes, volume!, dest, again.checked);
  });
  const buttons = el("div", "sheet-buttons");
  const format = button("清空存储卡…", "ghost", () => void openFormatSheet(volumes, volume, dest));
  format.classList.add("sheet-aside");
  buttons.append(format, button("取消", "ghost", () => sheet.close()), start);

  const head = el("div", "sheet-head");
  head.append(title);
  if (volumes.length > 1) {
    const pick = el("select");
    pick.setAttribute("aria-label", "存储卡");
    for (const v of volumes) {
      const o = el("option", undefined, v.name);
      o.value = v.path;
      pick.append(o);
    }
    pick.value = volume.path;
    pick.addEventListener("change", () => {
      volume = volumes.find((v) => v.path === pick.value)!;
      void refresh();
    });
    head.append(pick);
  } else head.append(el("span", undefined, volume.name));

  const update = () => {
    if (!plan) return;
    const extra = again.checked ? plan.missing.size : 0;
    const need = plan.new.size + extra;
    const full = need > plan.free;
    free.textContent = full ? `空间不足：需要 ${formatSize(need)}，只剩 ${formatSize(plan.free)}` : `剩余 ${formatSize(plan.free)}，按拍摄日期分文件夹`;
    free.classList.toggle("warn", full);
    start.disabled = full || !plan.total.files;
    // With nothing to copy it still tells whether the card can be cleared.
    start.textContent = plan.new.files || extra ? "开始导入" : "核对";
  };

  let asked = 0;
  const refresh = async () => {
    const mine = ++asked;
    plan = null;
    start.disabled = true;
    path.textContent = shortPath(dest);
    path.title = dest;
    free.textContent = "";
    againRow.hidden = true;
    again.checked = false;
    summary.replaceChildren(el("strong", undefined, "正在查看存储卡…"));
    let p: Plan;
    try {
      p = await Card.planImport(volume!.path, dest);
    } catch (e) {
      if (mine === asked) summary.replaceChildren(el("strong", "warn", e instanceof Error ? e.message : String(e)));
      return;
    }
    if (mine !== asked) return; // another folder or card was picked meanwhile
    plan = p;
    if (!p.total.files) summary.replaceChildren(el("strong", undefined, "这张卡上没有素材"));
    else if (!p.new.files) summary.replaceChildren(el("strong", undefined, "没有新素材"));
    else summary.replaceChildren(el("strong", undefined, `${describeCount(p.new)}，${formatSize(p.new.size)}`), el("span", undefined, `拍摄于 ${describeDays(p.days)}`));
    if (p.done.files) summary.append(el("span", undefined, `${p.new.files ? "另有 " : ""}${describeCount(p.done)}已经在电脑上，会自动跳过`));
    if (p.missing.files) {
      againRow.hidden = false;
      againText.replaceChildren(
        el("strong", undefined, `重新导入删掉的 ${describeCount(p.missing)}（${formatSize(p.missing.size)}）`),
        el("small", undefined, "之前导入过，后来从电脑上删除或移走了。不勾选则跳过"),
      );
    }
    update();
  };

  show(head, summary, folder, againRow, note, buttons);
  void refresh();
}

function describeTime(sec: number): string {
  if (sec < 60) return "不到 1 分钟";
  const m = Math.round(sec / 60);
  return m < 60 ? `约 ${m} 分钟` : `约 ${Math.floor(m / 60)} 小时 ${m % 60} 分钟`;
}

async function run(volumes: Volume[], volume: Volume, dest: string, again: boolean) {
  if (running) return;
  running = true;
  const title = $("#import-title");
  const pct = $("#import-pct");
  const detail = $("#import-detail");
  const bar = $<HTMLElement>("#import-panel .bar div");
  title.textContent = "正在准备导入…";
  pct.textContent = detail.textContent = "";
  bar.style.width = "0";
  panel.hidden = false;
  const began = performance.now();
  const progress = new Channel<Progress>((p) => {
    title.textContent = `${p.checking ? "正在核对" : "正在导入"} ${p.file}`;
    bar.style.width = `${p.fraction * 100}%`;
    pct.textContent = `${Math.floor(p.fraction * 100)}%`;
    const sec = (performance.now() - began) / 1000;
    const left = sec > 5 && p.fraction > 0.005 ? `，还剩${describeTime((sec * (1 - p.fraction)) / p.fraction)}` : "";
    detail.textContent = p.toCopy ? `${formatSize(p.copied)} / ${formatSize(p.toCopy)}${left}` : "";
  });
  try {
    const res = await Card.import(volume.path, dest, { again }, progress);
    if (res.canceled) hooks.toast(`已取消导入。${res.copied.files ? `已导入的 ${res.copied.files} 个文件会保留，` : ""}下次会从这里继续`);
    else showResult(res, volume, volumes, () => void openImportSheet(volumes, volume));
  } catch (e) {
    hooks.toast(`导入失败：${e instanceof Error ? e.message : String(e)}`, { error: true });
  } finally {
    running = false;
    panel.hidden = true;
    hooks.imported(dest);
  }
}

function showResult(res: Result, volume: Volume, volumes: Volume[], retry: () => void) {
  const head = el("div", "sheet-head");
  const body = el("div", "sheet-summary");
  const buttons = el("div", "sheet-buttons");
  const line = (text: string, cls?: string) => body.append(el("span", cls, text));

  if (res.copied.files) line(`新导入 ${describeCount(res.copied)}，${formatSize(res.copied.size)}，已逐个核对，与卡上一致。`);
  if (res.done.files) line(`${describeCount(res.done)}之前就在电脑上。`);

  if (res.complete) {
    head.append(el("h2", "ok", res.missing.files ? "导入完成" : "导入完成，可以放心清卡"));
    if (res.missing.files) line(`跳过了你之前删除或移走的 ${describeCount(res.missing)}。如果确定不再需要，就可以清卡了。`);
    line("重要的素材，建议先再备份一份到移动硬盘，再清空存储卡。");
  } else {
    head.append(el("h2", "warn", res.stopped ? `导入中断：${res.stopped}` : `有 ${res.failed.length} 项没有导入成功`));
    line("先不要清空存储卡。", "warn");
    line(res.stopped ? "已导入的会保留，问题解决后再次导入，会从中断的地方继续。" : "其他文件不受影响，可以重试，只会复制没成功的。");
    if (res.failed.length) {
      const list = el("ul", "sheet-failed");
      for (const f of res.failed) list.append(el("li", undefined, f));
      body.append(list);
    }
  }

  const reveal = button("在 Finder 中显示", "ghost", () => void Card.revealInFinder(res.dest));
  reveal.classList.add("sheet-aside");
  buttons.append(reveal);
  if (res.complete) {
    buttons.append(button("清空存储卡…", "", () => void openFormatSheet(volumes, volume, res.dest)));
    buttons.append(button("完成", "", () => sheet.close()));
    buttons.append(
      button("查看导入的素材", "primary", () => {
        sheet.close();
        hooks.open(res.dest);
      }),
    );
  } else {
    buttons.append(button("关闭", "", () => sheet.close()), button("重试", "primary", retry));
  }
  show(head, body, buttons);
  buttons.querySelector<HTMLButtonElement>(".primary")?.focus();
}

// ---------- formatting ----------

/**
 * Shows what formatting one of the cards would erase, whether all of it was
 * imported into dest, and formats it once the user agrees.
 */
export async function openFormatSheet(volumes: Volume[], current?: Volume, dest?: string) {
  if (running) {
    hooks.toast("正在导入，请等导入完成后再清空存储卡");
    return;
  }
  let volume = current ?? volumes[0];
  if (!volume) {
    hooks.toast("没有检测到存储卡，请插入后再试", { error: true });
    return;
  }
  const into = dest || store.get<string>("importDir", "") || (await Card.defaultImportDir());

  const head = el("div", "sheet-head");
  head.append(el("h2", undefined, "清空存储卡"));
  if (volumes.length > 1) {
    const pick = el("select");
    pick.setAttribute("aria-label", "存储卡");
    for (const v of volumes) {
      const o = el("option", undefined, v.name);
      o.value = v.path;
      pick.append(o);
    }
    pick.value = volume.path;
    pick.addEventListener("change", () => {
      volume = volumes.find((v) => v.path === pick.value)!;
      void refresh();
    });
    head.append(pick);
  } else head.append(el("span", undefined, volume.name));

  const summary = el("div", "sheet-summary");
  const ack = el("input");
  ack.type = "checkbox";
  const ackRow = el("label", "menu-option");
  const ackText = el("span");
  ackText.append(el("strong", undefined, "我知道没有导入的素材会永久丢失"));
  ackRow.append(ack, ackText);
  const note = el("p", "sheet-note", "清空后，建议先在相机里拍一段试试。如果相机提示需要格式化，在相机里再格式化一次即可。");
  const go = button("清空", "danger", () => void format(volume!, volumes));
  const importFirst = button("先导入", "", () => void openImportSheet(volumes, volume));
  const cancel = button("取消", "ghost", () => sheet.close());
  const buttons = el("div", "sheet-buttons");
  buttons.append(cancel, importFirst, go);

  let unsafe = true;
  let ready = false;
  const update = () => {
    ackRow.hidden = !ready || !unsafe;
    importFirst.hidden = !ready || !unsafe;
    go.disabled = !ready || (unsafe && !ack.checked);
  };
  ack.addEventListener("change", update);

  let asked = 0;
  const refresh = async () => {
    const mine = ++asked;
    ready = false;
    ack.checked = false;
    update();
    summary.replaceChildren(el("strong", undefined, "正在查看存储卡…"));
    let info: CardInfo;
    let plan: Plan | Error;
    try {
      [info, plan] = await Promise.all([
        Card.cardInfo(volume!.path),
        Card.planImport(volume!.path, into).catch((e: unknown) => (e instanceof Error ? e : new Error(String(e)))),
      ]);
    } catch (e) {
      if (mine === asked) summary.replaceChildren(el("strong", "warn", e instanceof Error ? e.message : String(e)));
      return;
    }
    if (mine !== asked) return;
    if (info.problem) {
      summary.replaceChildren(el("strong", "warn", info.problem));
      return;
    }
    const line = (text: string, cls?: string) => summary.append(el("span", cls, text));
    summary.replaceChildren(el("strong", undefined, `将格式化「${info.name}」，抹掉上面的全部内容，无法撤销`));
    line(`已用 ${formatSize(info.used)}，包括所有视频、照片和 MISC 里相机的索引，不会放进废纸篓。`);
    unsafe = false;
    if (plan instanceof Error) {
      unsafe = true;
      line(`无法确认素材是否已导入：${plan.message}`, "warn");
    } else if (plan.total.files) {
      const left = plus(plan.new, plan.unchecked);
      if (left.files) {
        unsafe = true;
        line(`还有 ${describeCount(left)}（${formatSize(left.size)}）没有导入到 ${shortPath(into)}。`, "warn");
        if (plan.unchecked.files) line(`其中 ${describeCount(plan.unchecked)}在电脑上有同名文件，但没有核对过内容。`, "warn");
      } else {
        const safe = minus(plan.done, plan.unchecked);
        if (safe.files) line(`卡上的 ${describeCount(safe)}都已导入 ${shortPath(into)}，并核对过。`, "ok");
      }
      if (plan.missing.files) line(`另有 ${describeCount(plan.missing)}导入后从电脑上删掉了，清空后就彻底找不回了。`);
    }
    if (info.trashed) line(`废纸篓里从这张卡删除的 ${info.trashed} 个文件也会一起清除。`);
    ready = true;
    update();
  };

  show(head, summary, ackRow, note, buttons);
  cancel.focus();
  void refresh();
}

async function format(volume: Volume, volumes: Volume[]) {
  if (formatting || running) return;
  formatting = true;
  hooks.release(volume);
  const head = el("div", "sheet-head");
  head.append(el("h2", undefined, `正在清空「${volume.name}」…`));
  const wait = el("div", "sheet-summary");
  wait.append(el("span", undefined, "通常需要十几秒。请不要拔出存储卡。"));
  show(head, wait);
  let res: FormatResult;
  try {
    res = await Card.formatCard(volume.path);
  } catch (e) {
    formatting = false;
    hooks.formatted(volume);
    const h = el("div", "sheet-head");
    h.append(el("h2", "warn", "清空失败"));
    const body = el("div", "sheet-summary");
    body.append(el("span", undefined, e instanceof Error ? e.message : String(e)));
    const buttons = el("div", "sheet-buttons");
    buttons.append(button("关闭", "", () => sheet.close()), button("重试", "primary", () => void openFormatSheet(volumes, volume)));
    show(h, body, buttons);
    return;
  }
  formatting = false;
  hooks.formatted(volume);

  const h = el("div", "sheet-head");
  h.append(el("h2", "ok", `已清空「${res.name}」`));
  const body = el("div", "sheet-summary");
  if (res.free) body.append(el("strong", undefined, `可用 ${formatSize(res.free)}`));
  body.append(el("span", undefined, res.mount ? "可以推出存储卡，放回相机了。" : "可以拔出存储卡，放回相机了。"));
  const buttons = el("div", "sheet-buttons");
  buttons.append(button("完成", res.mount ? "" : "primary", () => sheet.close()));
  if (res.mount) {
    buttons.append(
      button("推出存储卡", "primary", async (e) => {
        const b = e.currentTarget as HTMLButtonElement;
        b.disabled = true;
        b.textContent = "正在推出…";
        try {
          await Card.ejectCard(res.mount);
          sheet.close();
          hooks.toast(`已推出「${res.name}」，可以拔出存储卡了`);
        } catch (e) {
          body.append(el("span", "warn", e instanceof Error ? e.message : String(e)));
          b.disabled = false;
          b.textContent = "推出存储卡";
        }
        hooks.formatted(volume);
      }),
    );
  }
  show(h, body, buttons);
  buttons.querySelector<HTMLButtonElement>(".primary")?.focus();
}
