import type { LogicalClip, VideoInfo, VideoSegment } from "./mygo";
import { Card } from "./mygo";
import { describeRange, type Range } from "./export";
import { cueAt, formatCue, parseSRT, type Cue } from "./srt";
import { $, el, formatDuration, formatRecordNo, formatSize, releaseVideo, store } from "./util";

export type Quality = "lrf" | "mp4";
type VI = 0 | 1;

const RATES = [0.25, 0.5, 1, 1.5, 2, 4];

export interface PlayerOptions {
  mediaBase: string;
  /** Called after closing, with the clip that was shown. */
  onClose?: (last: LogicalClip) => void;
  /** The clip before (-1) or after (1) clip in the library's order, or null. */
  neighbor: (clip: LogicalClip, dir: -1 | 1) => LogicalClip | null;
}

/** "4K · 59.94fps · HEVC 10-bit · HLG", or "" when unknown. */
export function describeVideo(v: VideoInfo | null | undefined): string {
  if (!v || !v.width || !v.height) return "";
  const short = Math.min(v.width, v.height);
  const res =
    short >= 2160 ? "4K" : short >= 1512 ? "2.7K" : short >= 1080 ? "1080p" : short >= 720 ? "720p" : `${v.width}×${v.height}`;
  const parts = [v.height > v.width ? `${res} 竖屏` : res];
  if (v.fps > 0) parts.push(`${Number(v.fps.toFixed(2))}fps`);
  const codec = { hevc: "HEVC", h264: "H.264", prores: "ProRes", av1: "AV1" }[v.codec] ?? v.codec.toUpperCase();
  if (codec) parts.push(v.bitDepth > 8 ? `${codec} ${v.bitDepth}-bit` : codec);
  const transfer = { "arib-std-b67": "HLG", smpte2084: "HDR10" }[v.transfer];
  if (transfer) parts.push(transfer);
  return parts.join(" · ");
}

/** Why the browser may refuse a stream, from what ffprobe saw. */
function codecHint(v: VideoInfo | null | undefined): string {
  if (!v) return "";
  if (v.codec === "hevc" && v.tag === "hev1") return "该文件的 HEVC 标记为 hev1，macOS 自带解码器只支持 hvc1。";
  if (!["hevc", "h264"].includes(v.codec)) return `macOS 自带播放器不支持 ${v.codec.toUpperCase()} 编码。`;
  if (v.bitDepth > 10) return `macOS 不支持 ${v.bitDepth}-bit 视频的硬件解码。`;
  return "";
}

/**
 * Plays a clip's segments as one continuous video.
 *
 * Two <video> elements take turns: the visible one plays segment i while
 * the hidden one has segment i+1 loaded and parked at 0 s, so when i ends
 * the hidden one is shown and started at once. Positions are on the clip's
 * virtual timeline: segment i covers [offset_i, offset_i + duration_i).
 */
export class Player {
  private clip: LogicalClip | null = null;
  private quality: Quality = "lrf";
  private readonly videos: [HTMLVideoElement, HTMLVideoElement];
  /** The segment index each video element has loaded, or -1. */
  private loaded: [number, number] = [-1, -1];
  /** A local time to seek to once a video's metadata arrives. */
  private pending: [number | null, number | null] = [null, null];
  /** The last error of each element that was dealt with. */
  private handledError: [MediaError | null, MediaError | null] = [null, null];
  private active: VI = 0;
  private seg = 0;
  private wantPlay = false;
  private raf = 0;
  /** Fires just before the active segment ends, to start the next one. */
  private switchTimer = 0;
  /** Set once the other quality was tried after an error, so it is not tried again. */
  private fellBack = false;

  private volume = store.get<number>("volume", 1);
  private muted = store.get<boolean>("muted", false);
  private rate = store.get<number>("rate", 1);
  private fullScreen = false;
  /** The player put the window in full screen, so it takes it out when closed. */
  private ownsFullScreen = false;
  private idleTimer = 0;
  private overChrome = false;

  private osdOn = store.get<boolean>("osd", false);
  private readonly cues = new Map<string, Cue[] | "loading" | "failed">();
  private osdShown = "";

  /** The part of the clip marked for export, in seconds; null where unset. */
  private inPoint: number | null = null;
  private outPoint: number | null = null;

  private dragging = false;
  private dragTime = 0;
  private dragWasPlaying = false;
  private lastScrubSeek = 0;
  private errorText = "";
  private noteTimer = 0;

  private readonly root = $("#player");
  private readonly controls = $(".controls");
  private readonly timeline = $("#p-timeline");
  private readonly fill = $(".timeline .fill");
  private readonly knob = $(".timeline .knob");
  private readonly seams = $(".timeline .seams");
  private readonly tip = $(".timeline .hover-tip");
  private readonly timeText = $("#p-time");
  private readonly segText = $("#p-seg");
  private readonly spinner = $("#p-spinner");
  private readonly errorBox = $("#p-error");
  private readonly note = $("#p-note");
  private readonly osd = $("#p-osd");
  private readonly qLrf = $<HTMLButtonElement>("#q-lrf");
  private readonly qMp4 = $<HTMLButtonElement>("#q-mp4");
  private readonly prevBtn = $<HTMLButtonElement>("#p-prev");
  private readonly nextBtn = $<HTMLButtonElement>("#p-next");
  private readonly muteBtn = $<HTMLButtonElement>("#p-mute");
  private readonly volumeInput = $<HTMLInputElement>("#p-volume");
  private readonly rateSelect = $<HTMLSelectElement>("#p-rate");
  private readonly osdBtn = $<HTMLButtonElement>("#p-osd-toggle");
  private readonly fsBtn = $<HTMLButtonElement>("#p-fs");
  private readonly rangeBar = $(".timeline .range");
  private readonly rangeChip = $("#p-range");

  constructor(private readonly opts: PlayerOptions) {
    this.videos = [$<HTMLVideoElement>("#video-a"), $<HTMLVideoElement>("#video-b")];
    this.wireVideo(this.videos[0], 0);
    this.wireVideo(this.videos[1], 1);
    this.wireTimeline();
    this.wireChrome();
    this.rateSelect.replaceChildren(
      ...RATES.map((r) => {
        const o = el("option", undefined, `${r}×`);
        o.value = String(r);
        return o;
      }),
    );
    this.applyAudio();
    this.applyRate();
    this.renderOsdButton();

    $("#p-back").addEventListener("click", () => this.close());
    $("#p-play").addEventListener("click", () => this.toggle());
    const stage = $("#p-stage");
    stage.addEventListener("click", (e) => {
      if (e.target === stage || e.target instanceof HTMLVideoElement) this.toggle();
    });
    // A double click toggles twice (back to where it was) and full screen.
    stage.addEventListener("dblclick", () => this.toggleFullScreen());
    $("#p-reveal").addEventListener("click", () => {
      const s = this.clip?.segments[this.seg];
      if (s) void Card.revealInFinder(s.path);
    });
    this.qLrf.addEventListener("click", () => this.setQuality("lrf"));
    this.qMp4.addEventListener("click", () => this.setQuality("mp4"));
    this.prevBtn.addEventListener("click", () => this.step(-1));
    this.nextBtn.addEventListener("click", () => this.step(1));
    this.muteBtn.addEventListener("click", () => this.setMuted(!this.muted));
    this.volumeInput.addEventListener("input", () => this.setVolume(Number(this.volumeInput.value)));
    this.volumeInput.addEventListener("change", () => this.volumeInput.blur());
    this.rateSelect.addEventListener("change", () => {
      this.setRate(Number(this.rateSelect.value));
      this.rateSelect.blur();
    });
    this.osdBtn.addEventListener("click", () => this.toggleOsd());
    this.fsBtn.addEventListener("click", () => this.toggleFullScreen());
    $("#p-in").addEventListener("click", () => this.markIn());
    $("#p-out").addEventListener("click", () => this.markOut());
    this.rangeChip.querySelector("button")!.addEventListener("click", () => this.clearRange());
  }

  private get standby(): VI {
    return this.active === 0 ? 1 : 0;
  }

  get isOpen() {
    return this.clip !== null;
  }

  /** The clip being played, or null when closed. */
  get current(): LogicalClip | null {
    return this.clip;
  }

  open(clip: LogicalClip) {
    if (this.clip?.id !== clip.id) this.cues.clear();
    cancelAnimationFrame(this.raf);
    this.cancelSwitch();
    this.videos.forEach(releaseVideo);
    this.clip = clip;
    this.errorText = "";
    this.fellBack = false;
    this.handledError = [null, null];
    const preferred = store.get<Quality>("quality", "lrf");
    this.quality = preferred === "lrf" && clip.anyLrf ? "lrf" : "mp4";

    $("#p-title").textContent = clip.title;
    const parts = [formatDuration(clip.totalDuration), formatSize(clip.totalSize)];
    if (clip.segments.length > 1) parts.unshift(`${clip.segments.length} 段`);
    if (clip.recordNo) parts.push(formatRecordNo(clip.recordNo));
    $("#p-meta").textContent = parts.join(" · ");
    const info = $("#p-info");
    info.textContent = describeVideo(clip.video);
    info.title = clip.video ? `${clip.video.width}×${clip.video.height} ${clip.video.profile}`.trim() : "";
    info.hidden = !info.textContent;
    this.qLrf.disabled = !clip.anyLrf;
    this.qLrf.title = !clip.anyLrf
      ? "这段视频没有 .LRF 代理文件"
      : clip.hasLrf
        ? "低码率代理文件 (.LRF)，拖动更快"
        : "部分分段没有 .LRF 代理文件，这些分段会播放原画";
    this.renderQuality();
    this.osdBtn.hidden = !clip.segments.some((s) => s.srtPath);
    this.inPoint = this.outPoint = null;
    this.renderRange();
    this.renderOsd("");
    this.prevBtn.disabled = !this.opts.neighbor(clip, -1);
    this.nextBtn.disabled = !this.opts.neighbor(clip, 1);

    this.seams.replaceChildren();
    for (const s of clip.segments.slice(1)) {
      const tick = el("i");
      tick.style.left = `${(s.offset / clip.totalDuration) * 100}%`;
      this.seams.append(tick);
    }

    this.root.hidden = false;
    this.loaded = [-1, -1];
    this.pending = [null, null];
    this.active = 0;
    this.seg = 0;
    this.videos[0].classList.add("active");
    this.videos[1].classList.remove("active");
    this.wantPlay = true;
    this.seek(0);
    this.poke();
    this.tick();
  }

  close() {
    const last = this.clip;
    if (!last) return;
    cancelAnimationFrame(this.raf);
    this.cancelSwitch();
    clearTimeout(this.idleTimer);
    this.videos.forEach(releaseVideo);
    this.loaded = [-1, -1];
    this.clip = null;
    this.wantPlay = false;
    this.cues.clear();
    this.root.hidden = true;
    if (this.ownsFullScreen && this.fullScreen) void Card.setFullScreen(false);
    this.ownsFullScreen = false;
    this.opts.onClose?.(last);
  }

  /** Opens the clip before (-1) or after (1) this one. */
  step(dir: -1 | 1) {
    const next = this.clip && this.opts.neighbor(this.clip, dir);
    if (next) this.open(next);
  }

  handleKey(e: KeyboardEvent) {
    const fps = this.clip?.video?.fps || 30;
    switch (e.key) {
      case " ":
      case "k":
      case "K":
        this.toggle();
        break;
      case "ArrowLeft":
        this.seek(this.currentTime() - (e.shiftKey ? 1 : 5));
        break;
      case "ArrowRight":
        this.seek(this.currentTime() + (e.shiftKey ? 1 : 5));
        break;
      case "j":
      case "J":
        this.seek(this.currentTime() - 10);
        break;
      case "l":
      case "L":
        this.seek(this.currentTime() + 10);
        break;
      case ",":
      case ".":
        this.pause();
        this.seek(this.currentTime() + (e.key === "," ? -1 : 1) / fps);
        break;
      case "Home":
        this.seek(0);
        break;
      case "End":
        this.seek(this.clip?.totalDuration ?? 0);
        break;
      case "ArrowUp":
        this.setVolume(this.volume + 0.1);
        this.flash(`音量 ${Math.round(this.volume * 100)}%`);
        break;
      case "ArrowDown":
        this.setVolume(this.volume - 0.1);
        this.flash(`音量 ${Math.round(this.volume * 100)}%`);
        break;
      case "m":
      case "M":
        this.setMuted(!this.muted);
        this.flash(this.muted ? "已静音" : "取消静音");
        break;
      case "<":
      case ">": {
        const i = RATES.indexOf(this.rate);
        const next = RATES[Math.max(0, Math.min(RATES.length - 1, (i < 0 ? 2 : i) + (e.key === "<" ? -1 : 1)))]!;
        this.setRate(next);
        this.flash(`${next}× 速度`);
        break;
      }
      case "N":
        if (!e.shiftKey) return;
        this.step(1);
        break;
      case "P":
        if (!e.shiftKey) return;
        this.step(-1);
        break;
      case "f":
      case "F":
        this.toggleFullScreen();
        break;
      case "t":
      case "T":
        if (this.osdBtn.hidden) return;
        this.toggleOsd();
        break;
      case "i":
      case "I":
        this.markIn();
        break;
      case "o":
      case "O":
        this.markOut();
        break;
      case "x":
      case "X":
        if (this.inPoint == null && this.outPoint == null) return;
        this.clearRange();
        break;
      case "Escape":
        if (this.fullScreen) void Card.setFullScreen(false);
        else this.close();
        break;
      default:
        if (/^[0-9]$/.test(e.key) && this.clip) {
          this.seek((Number(e.key) / 10) * this.clip.totalDuration);
          break;
        }
        return;
    }
    e.preventDefault();
    this.poke();
  }

  // ---- playback ----

  private url(i: number): string {
    const s = this.clip!.segments[i]!;
    return `${this.opts.mediaBase}media/${s.id}${this.quality === "lrf" && s.lrfPath ? "?q=lrf" : ""}`;
  }

  private load(vi: VI, i: number) {
    const v = this.videos[vi];
    // A failed element is loaded again, so a seek retries it.
    if (this.loaded[vi] === i && !v.error) return;
    v.src = this.url(i);
    this.loaded[vi] = i;
    this.pending[vi] = null;
  }

  private setLocal(vi: VI, t: number) {
    const v = this.videos[vi];
    if (v.readyState >= HTMLMediaElement.HAVE_METADATA) {
      if (Math.abs(v.currentTime - t) > 0.001) v.currentTime = t;
      this.pending[vi] = null;
    } else {
      this.pending[vi] = t;
    }
  }

  private activate(vi: VI) {
    if (vi === this.active) return;
    const old = this.videos[this.active];
    const next = this.videos[vi];
    next.classList.add("active");
    old.classList.remove("active");
    old.pause();
    this.active = vi;
  }

  /** Loads the segment after the current one into the hidden element. */
  private preloadNext() {
    const n = this.seg + 1;
    if (!this.clip || n >= this.clip.segments.length) return;
    const sb = this.standby;
    this.load(sb, n);
    this.videos[sb].pause();
    this.setLocal(sb, 0);
  }

  private playActive() {
    this.videos[this.active].play().catch(() => {
      /* interrupted by a pause or a new source: nothing to do */
    });
  }

  private segmentAt(t: number): number {
    const segs = this.clip!.segments;
    let i = 0;
    while (i + 1 < segs.length && segs[i + 1]!.offset <= t) i++;
    return i;
  }

  currentTime(): number {
    if (!this.clip) return 0;
    if (this.dragging) return this.dragTime;
    const local = this.pending[this.active] ?? this.videos[this.active].currentTime;
    return this.clip.segments[this.seg]!.offset + local;
  }

  seek(t: number) {
    const clip = this.clip;
    if (!clip) return;
    this.cancelSwitch();
    t = Math.max(0, Math.min(t, clip.totalDuration - 0.05));
    const i = this.segmentAt(t);
    const local = t - clip.segments[i]!.offset;
    if (this.loaded[this.active] !== i || this.videos[this.active].error) {
      if (this.loaded[this.standby] === i && !this.videos[this.standby].error) this.activate(this.standby);
      else this.load(this.active, i);
    }
    this.seg = i;
    this.errorText = "";
    this.setLocal(this.active, local);
    this.preloadNext();
    if (this.wantPlay) this.playActive();
  }

  /** Moves on to the next segment when the current one ends. */
  private advance() {
    const clip = this.clip;
    if (!clip) return;
    if (this.seg + 1 >= clip.segments.length) {
      this.wantPlay = false;
      this.poke();
      return;
    }
    this.cancelSwitch();
    const next = this.seg + 1;
    const sb = this.standby;
    this.load(sb, next);
    this.setLocal(sb, 0);
    this.seg = next;
    // Start the next segment before revealing it, so its first frame and
    // sound follow the last ones of this segment as closely as possible.
    if (this.wantPlay) this.videos[sb].play().catch(() => {});
    this.activate(sb);
    this.preloadNext();
  }

  private cancelSwitch() {
    clearTimeout(this.switchTimer);
    this.switchTimer = 0;
  }

  /**
   * timeupdate comes about every 250 ms: when the segment has less than that
   * left and the next one is ready, a timer starts the next one on time
   * instead of waiting for "ended", which comes late.
   */
  private scheduleSwitch(v: HTMLVideoElement) {
    if (this.switchTimer || !this.wantPlay || v.paused || !this.clip) return;
    const remaining = (v.duration - v.currentTime) / (v.playbackRate || 1);
    const sb = this.standby;
    if (!(remaining > 0 && remaining < 0.35)) return;
    if (this.loaded[sb] !== this.seg + 1 || this.videos[sb].readyState < HTMLMediaElement.HAVE_FUTURE_DATA) return;
    const seg = this.seg;
    this.switchTimer = window.setTimeout(
      () => {
        this.switchTimer = 0;
        if (this.clip && this.seg === seg && this.wantPlay) this.advance();
      },
      Math.max(0, remaining * 1000 - 30),
    );
  }

  toggle() {
    if (!this.clip) return;
    if (this.wantPlay) this.pause();
    else this.play();
  }

  /** Pauses playback and reports whether it was playing. */
  pause(): boolean {
    if (!this.clip || !this.wantPlay) return false;
    this.wantPlay = false;
    this.cancelSwitch();
    this.videos[this.active].pause();
    this.poke();
    return true;
  }

  /** Resumes playback, restarting from 0 if already at the end. */
  play() {
    if (!this.clip || this.wantPlay) return;
    if (this.currentTime() >= this.clip.totalDuration - 0.1) this.seek(0);
    this.wantPlay = true;
    this.playActive();
    this.poke();
  }

  setQuality(q: Quality, remember = true) {
    if (!this.clip || q === this.quality || (q === "lrf" && !this.clip.anyLrf)) return;
    const t = this.currentTime();
    this.quality = q;
    if (remember) store.set("quality", q);
    this.renderQuality();
    this.videos.forEach((v) => v.pause());
    this.loaded = [-1, -1];
    this.pending = [null, null];
    this.handledError = [null, null];
    this.seek(t);
  }

  private renderQuality() {
    this.qLrf.setAttribute("aria-checked", String(this.quality === "lrf"));
    this.qMp4.setAttribute("aria-checked", String(this.quality === "mp4"));
  }

  // ---- the part to export ----

  /** The marked part of the clip, or null when none is marked. */
  get range(): Range | null {
    if (!this.clip || (this.inPoint == null && this.outPoint == null)) return null;
    const start = this.inPoint ?? 0;
    const end = this.outPoint ?? this.clip.totalDuration;
    return end - start >= 0.5 ? { start, end } : null;
  }

  /** Marks where the part to export starts; an end before it is dropped. */
  markIn() {
    if (!this.clip) return;
    const t = this.currentTime();
    this.inPoint = t;
    if (this.outPoint != null && this.outPoint - t < 0.5) this.outPoint = null;
    this.renderRange();
    this.flash(`起点 ${formatDuration(t)}`);
  }

  /** Marks where the part to export ends; a start after it is dropped. */
  markOut() {
    if (!this.clip) return;
    const t = this.currentTime();
    this.outPoint = t;
    if (this.inPoint != null && t - this.inPoint < 0.5) this.inPoint = null;
    this.renderRange();
    this.flash(`终点 ${formatDuration(t)}`);
  }

  clearRange() {
    this.inPoint = this.outPoint = null;
    this.renderRange();
  }

  private renderRange() {
    const r = this.range;
    const total = this.clip?.totalDuration ?? 0;
    this.rangeBar.hidden = !r || total <= 0;
    this.rangeChip.hidden = !r;
    if (!r || total <= 0) return;
    this.rangeBar.style.left = `${(r.start / total) * 100}%`;
    this.rangeBar.style.width = `${((r.end - r.start) / total) * 100}%`;
    this.rangeChip.querySelector("span")!.textContent = `片段 ${describeRange(r)}`;
    this.rangeChip.title = "导出时可以只导出这一段";
  }

  // ---- volume, speed, full screen ----

  setVolume(v: number) {
    this.volume = Math.max(0, Math.min(1, Math.round(v * 100) / 100));
    if (this.volume > 0) this.muted = false;
    store.set("volume", this.volume);
    store.set("muted", this.muted);
    this.applyAudio();
  }

  setMuted(m: boolean) {
    this.muted = m;
    if (!m && this.volume === 0) this.volume = 0.5;
    store.set("muted", m);
    store.set("volume", this.volume);
    this.applyAudio();
  }

  private applyAudio() {
    for (const v of this.videos) {
      v.volume = this.volume;
      v.muted = this.muted;
    }
    const silent = this.muted || this.volume === 0;
    this.volumeInput.value = String(silent ? 0 : this.volume);
    this.volumeInput.style.setProperty("--level", `${(silent ? 0 : this.volume) * 100}%`);
    this.muteBtn.classList.toggle("muted", silent);
    this.muteBtn.classList.toggle("low", !silent && this.volume < 0.5);
    this.muteBtn.setAttribute("aria-label", silent ? "取消静音" : "静音");
  }

  setRate(r: number) {
    this.rate = RATES.includes(r) ? r : 1;
    store.set("rate", this.rate);
    this.applyRate();
  }

  private applyRate() {
    for (const v of this.videos) {
      // A new src resets playbackRate to defaultPlaybackRate.
      v.defaultPlaybackRate = this.rate;
      v.playbackRate = this.rate;
    }
    this.rateSelect.value = String(this.rate);
    this.rateSelect.classList.toggle("changed", this.rate !== 1);
  }

  toggleFullScreen() {
    const on = !this.fullScreen;
    if (on) this.ownsFullScreen = true;
    void Card.setFullScreen(on);
  }

  /** Follows the window's full-screen state, however it changed. */
  setFullScreenState(on: boolean) {
    this.fullScreen = on;
    if (!on) this.ownsFullScreen = false;
    this.root.classList.toggle("fullscreen", on);
    this.fsBtn.classList.toggle("on", on);
    this.fsBtn.title = on ? "退出全屏 (F / Esc)" : "全屏 (F)";
    this.poke();
  }

  /** Shows the controls, and hides them again after a while in full screen. */
  private poke() {
    this.root.classList.remove("idle");
    clearTimeout(this.idleTimer);
    this.idleTimer = window.setTimeout(() => {
      if (this.fullScreen && this.wantPlay && !this.dragging && !this.overChrome) this.root.classList.add("idle");
    }, 2500);
  }

  private wireChrome() {
    this.root.addEventListener("pointermove", () => this.poke());
    for (const part of [$(".player .player-top"), this.controls]) {
      part.addEventListener("pointerenter", () => (this.overChrome = true));
      part.addEventListener("pointerleave", () => {
        this.overChrome = false;
        this.poke();
      });
    }
  }

  /** Shows a short message over the picture. */
  private flash(text: string, ms = 1200) {
    this.note.textContent = text;
    this.note.hidden = false;
    clearTimeout(this.noteTimer);
    this.noteTimer = window.setTimeout(() => (this.note.hidden = true), ms);
  }

  // ---- telemetry (.SRT) ----

  private toggleOsd() {
    this.osdOn = !this.osdOn;
    store.set("osd", this.osdOn);
    this.renderOsdButton();
    if (!this.osdOn) this.renderOsd("");
  }

  private renderOsdButton() {
    this.osdBtn.setAttribute("aria-pressed", String(this.osdOn));
  }

  private cuesFor(s: VideoSegment): Cue[] | null {
    const got = this.cues.get(s.id);
    if (Array.isArray(got)) return got;
    if (got) return null;
    this.cues.set(s.id, "loading");
    const clipId = this.clip?.id;
    fetch(`${this.opts.mediaBase}srt/${s.id}`)
      .then((r) => (r.ok ? r.text() : Promise.reject(new Error(String(r.status)))))
      .then((text) => {
        if (this.clip?.id === clipId) this.cues.set(s.id, parseSRT(text));
      })
      .catch(() => {
        if (this.clip?.id === clipId) this.cues.set(s.id, "failed");
      });
    return null;
  }

  private updateOsd(t: number, segIndex: number) {
    if (!this.osdOn || !this.clip) return;
    const s = this.clip.segments[segIndex];
    const cues = s?.srtPath ? this.cuesFor(s) : null;
    const cue = cues ? cueAt(cues, t - s!.offset) : null;
    this.renderOsd(cue ? formatCue(cue.text).join("\n") : s?.srtPath ? this.osdShown : "");
  }

  private renderOsd(text: string) {
    if (text === this.osdShown && this.osd.hidden === !text) return;
    this.osdShown = text;
    this.osd.textContent = text;
    this.osd.hidden = !text;
  }

  // ---- errors ----

  private wireVideo(v: HTMLVideoElement, vi: VI) {
    v.addEventListener("loadedmetadata", () => {
      const p = this.pending[vi];
      if (p != null) {
        v.currentTime = p;
        this.pending[vi] = null;
      }
      v.playbackRate = this.rate;
    });
    v.addEventListener("timeupdate", () => {
      if (vi === this.active) this.scheduleSwitch(v);
    });
    v.addEventListener("ended", () => {
      if (vi === this.active && this.clip) this.advance();
    });
    v.addEventListener("error", () => this.checkError());
  }

  /**
   * Deals with a failure of the visible element once: tries the other
   * quality if that may help, else says what is wrong. The hidden element's
   * failure surfaces when it becomes the visible one.
   */
  private checkError() {
    const vi = this.active;
    const v = this.videos[vi];
    const err = v.error;
    if (!this.clip || !err || err === this.handledError[vi]) return;
    this.handledError[vi] = err;
    const seg = this.clip.segments[this.seg]!;
    const usingProxy = this.quality === "lrf" && !!seg.lrfPath;

    if (err.code !== MediaError.MEDIA_ERR_ABORTED && err.code !== MediaError.MEDIA_ERR_NETWORK && !this.fellBack) {
      if (!usingProxy && seg.lrfPath) {
        this.fellBack = true;
        this.setQuality("lrf", false);
        this.flash("原画无法在这台 Mac 上解码，已切换到流畅预览", 5000);
        return;
      }
      if (usingProxy) {
        this.fellBack = true;
        this.setQuality("mp4", false);
        this.flash(".LRF 代理文件无法播放，已切换到原画", 5000);
        return;
      }
    }

    const name = usingProxy ? seg.lrfPath.split("/").pop()! : seg.fileName;
    let why: string;
    switch (err.code) {
      case MediaError.MEDIA_ERR_NETWORK:
        why = "读取文件失败，存储卡可能已拔出或文件已被移动。";
        break;
      case MediaError.MEDIA_ERR_DECODE:
        why = "文件已损坏或未录制完整，无法解码。";
        break;
      case MediaError.MEDIA_ERR_SRC_NOT_SUPPORTED:
        why = codecHint(seg.video) || "格式不受支持，文件可能已损坏。";
        break;
      default:
        why = `错误码 ${err.code}。`;
    }
    const tip = err.code === MediaError.MEDIA_ERR_NETWORK ? "" : "\n可点「Finder」后用 IINA 或 VLC 打开。";
    this.errorText = `无法播放 ${name}\n${why}${tip}`;
    // Nothing will play: show the play button, so a click (or a seek) retries.
    this.wantPlay = false;
    this.cancelSwitch();
  }

  // ---- timeline ----

  private timeAtX(clientX: number): number {
    const r = this.timeline.getBoundingClientRect();
    const ratio = Math.max(0, Math.min(1, (clientX - r.left) / r.width));
    return ratio * (this.clip?.totalDuration ?? 0);
  }

  private wireTimeline() {
    const tl = this.timeline;
    tl.addEventListener("pointerdown", (e) => {
      if (!this.clip || e.button !== 0) return;
      tl.setPointerCapture(e.pointerId);
      this.dragging = true;
      this.dragWasPlaying = this.wantPlay;
      this.wantPlay = false;
      this.videos[this.active].pause();
      tl.classList.add("dragging");
      this.scrub(e.clientX, true);
    });
    tl.addEventListener("pointermove", (e) => {
      if (!this.clip) return;
      const t = this.timeAtX(e.clientX);
      const r = tl.getBoundingClientRect();
      this.tip.hidden = false;
      this.tip.textContent = formatDuration(t);
      this.tip.style.left = `${Math.max(0, Math.min(r.width, e.clientX - r.left))}px`;
      if (this.dragging) this.scrub(e.clientX, false);
    });
    tl.addEventListener("pointerleave", () => {
      if (!this.dragging) this.tip.hidden = true;
    });
    const end = (e: PointerEvent) => {
      if (!this.dragging) return;
      this.dragging = false;
      tl.classList.remove("dragging");
      this.tip.hidden = true;
      this.wantPlay = this.dragWasPlaying;
      this.seek(this.timeAtX(e.clientX));
    };
    tl.addEventListener("pointerup", end);
    tl.addEventListener("pointercancel", end);
  }

  /** Follows the pointer, seeking the picture a few times a second. */
  private scrub(clientX: number, force: boolean) {
    this.dragTime = this.timeAtX(clientX);
    const now = performance.now();
    if (force || now - this.lastScrubSeek > 120) {
      this.lastScrubSeek = now;
      this.dragging = false; // seek() reads the real position, not dragTime
      this.seek(this.dragTime);
      this.dragging = true;
    }
  }

  // ---- UI loop ----

  private tick = () => {
    if (!this.clip) return;
    const clip = this.clip;
    this.checkError();
    const t = this.currentTime();
    const pct = clip.totalDuration > 0 ? (t / clip.totalDuration) * 100 : 0;
    this.fill.style.width = `${pct}%`;
    this.knob.style.left = `${pct}%`;
    this.timeText.textContent = `${formatDuration(t)} / ${formatDuration(clip.totalDuration)}`;
    const shownSeg = this.dragging ? this.segmentAt(t) : this.seg;
    this.segText.textContent = clip.segments.length > 1 ? `第 ${shownSeg + 1} / ${clip.segments.length} 段` : "";
    this.controls.classList.toggle("playing", this.wantPlay);
    this.updateOsd(t, shownSeg);

    const v = this.videos[this.active];
    const busy = v.seeking || (this.wantPlay && v.readyState < HTMLMediaElement.HAVE_FUTURE_DATA);
    this.spinner.hidden = !busy || !!this.errorText;
    this.errorBox.hidden = !this.errorText;
    if (this.errorBox.textContent !== this.errorText) this.errorBox.textContent = this.errorText;

    this.raf = requestAnimationFrame(this.tick);
  };
}
