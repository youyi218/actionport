import { Card, type Info, type Photo } from "./mygo";
import { $, formatSize } from "./util";

/** The most a photo is enlarged: 4 screen pixels for each of its pixels. */
const MAX_ZOOM = 4;

/** "1/60s", "2s". */
function shutter(sec: number): string {
  if (sec >= 0.3) return `${Number(sec.toFixed(1))}s`;
  return `1/${Math.round(1 / sec)}s`;
}

/** The shooting details of a photo on one line, or "". */
export function describeExif(x: Info): string {
  const parts: string[] = [];
  const camera = x.model && !x.model.toLowerCase().startsWith(x.make.toLowerCase()) ? `${x.make} ${x.model}` : x.model || x.make;
  if (camera) parts.push(camera.trim());
  if (x.iso) parts.push(`ISO ${x.iso}`);
  if (x.exposure > 0) parts.push(shutter(x.exposure));
  if (x.fNumber > 0) parts.push(`f/${Number(x.fNumber.toFixed(1))}`);
  if (x.hasBias) parts.push(`EV ${x.bias > 0 ? "+" : x.bias < 0 ? "−" : ""}${Math.abs(x.bias)}`);
  if (x.focal35) parts.push(`${x.focal35}mm`);
  else if (x.focal > 0) parts.push(`${Number(x.focal.toFixed(1))}mm`);
  if (x.width && x.height) parts.push(`${x.width}×${x.height}`);
  return parts.join(" · ");
}

/**
 * Shows photos one at a time. A photo first fits the window; double-click,
 * Space, pinch or + enlarge it up to 400 %, and dragging or scrolling moves
 * it. Moving to the next photo keeps the zoom and the spot looked at, to
 * compare the sharpness of similar shots.
 */
export class Lightbox {
  private photos: Photo[] = [];
  private index = 0;
  private readonly root = $("#lightbox");
  private readonly stage = $(".lb-stage");
  private readonly img = $<HTMLImageElement>("#lb-img");
  private readonly zoomChip = $<HTMLButtonElement>("#lb-zoom");
  private readonly exifText = $("#lb-exif");

  /** Screen pixels per photo pixel. */
  private z = 1;
  /** Where the photo's top left corner is in the stage. */
  private x = 0;
  private y = 0;
  /** The zoom and the photo point at the stage's center to carry to the next photo, or null to fit it. */
  private carry: { z: number; u: number; v: number } | null = null;
  private drag: { id: number; x: number; y: number } | null = null;
  private gestureStart = 0;

  constructor(private readonly mediaURL: (id: string) => string) {
    $("#lb-back").addEventListener("click", () => this.close());
    $("#lb-prev").addEventListener("click", () => this.show(this.index - 1));
    $("#lb-next").addEventListener("click", () => this.show(this.index + 1));
    $("#lb-reveal").addEventListener("click", () => {
      const p = this.photos[this.index];
      if (p) void Card.revealInFinder(p.path);
    });
    this.zoomChip.addEventListener("click", () => this.toggleZoom());
    this.img.addEventListener("load", () => this.placeNew());
    window.addEventListener("resize", () => {
      if (!this.isOpen || !this.img.naturalWidth) return;
      if (this.zoomed) this.clampAndApply();
      else this.fit();
    });
    this.wireGestures();
  }

  get isOpen() {
    return !this.root.hidden;
  }

  /** The photo shown, or null when closed. */
  get current(): Photo | null {
    return this.isOpen ? (this.photos[this.index] ?? null) : null;
  }

  /** Swaps in a new list, as after a deletion, and shows photos[index]. */
  replace(photos: Photo[], index: number) {
    if (!photos.length) return this.close();
    this.photos = photos;
    this.show(Math.max(0, Math.min(index, photos.length - 1)));
  }

  open(photos: Photo[], index: number) {
    this.photos = photos;
    this.carry = null;
    this.root.hidden = false;
    this.show(index);
  }

  close() {
    this.root.hidden = true;
    this.img.removeAttribute("src");
    this.carry = null;
  }

  private show(i: number) {
    if (i < 0 || i >= this.photos.length) return;
    // Keep the zoom and the spot looked at for the next photo.
    if (this.zoomed && this.img.naturalWidth) {
      const r = this.stage.getBoundingClientRect();
      this.carry = {
        z: this.z,
        u: (r.width / 2 - this.x) / (this.img.naturalWidth * this.z),
        v: (r.height / 2 - this.y) / (this.img.naturalHeight * this.z),
      };
    } else this.carry = null;
    this.index = i;
    const p = this.photos[i]!;
    this.img.classList.remove("ready");
    this.img.src = this.mediaURL(p.id);
    $("#lb-title").textContent = p.fileName;
    $("#lb-meta").textContent = [p.title, formatSize(p.size), p.rawPath ? "含 RAW (.DNG)" : "", `${i + 1} / ${this.photos.length}`]
      .filter(Boolean)
      .join(" · ");
    $<HTMLButtonElement>("#lb-prev").disabled = i === 0;
    $<HTMLButtonElement>("#lb-next").disabled = i === this.photos.length - 1;
    this.exifText.hidden = true;
    Card.photoInfo(p.id)
      .then((info) => {
        if (this.current?.id !== p.id) return;
        this.exifText.textContent = describeExif(info);
        this.exifText.hidden = !this.exifText.textContent;
      })
      .catch(() => {
        /* no EXIF (a PNG, say): nothing to show */
      });
  }

  handleKey(e: KeyboardEvent) {
    const r = this.stage.getBoundingClientRect();
    const cx = r.width / 2;
    const cy = r.height / 2;
    switch (e.key) {
      case "Escape":
        if (this.zoomed) this.fit();
        else this.close();
        break;
      case "ArrowLeft":
        this.show(this.index - 1);
        break;
      case "ArrowRight":
        this.show(this.index + 1);
        break;
      case " ":
      case "z":
      case "Z":
        this.toggleZoom();
        break;
      case "+":
      case "=":
        this.zoomAt(this.z * 1.5, cx, cy);
        break;
      case "-":
        this.zoomAt(this.z / 1.5, cx, cy);
        break;
      case "0":
        this.fit();
        break;
      case "1":
        this.zoomAt(1, cx, cy);
        break;
      default:
        return;
    }
    e.preventDefault();
  }

  // ---- zoom ----

  /** The zoom at which the whole photo fits, never above 100 %. */
  private get fitZ(): number {
    const r = this.stage.getBoundingClientRect();
    const w = this.img.naturalWidth;
    const h = this.img.naturalHeight;
    if (!w || !h || !r.width || !r.height) return 1;
    return Math.min(r.width / w, r.height / h, 1);
  }

  private get zoomed(): boolean {
    return this.z > this.fitZ * 1.001;
  }

  /** Lays out a photo that just loaded: fitted, or as the last one was. */
  private placeNew() {
    const c = this.carry;
    if (c && this.img.naturalWidth) {
      const r = this.stage.getBoundingClientRect();
      this.z = Math.max(this.fitZ, Math.min(MAX_ZOOM, c.z));
      this.x = r.width / 2 - c.u * this.img.naturalWidth * this.z;
      this.y = r.height / 2 - c.v * this.img.naturalHeight * this.z;
      this.clampAndApply();
    } else this.fit();
    this.img.classList.add("ready");
  }

  private fit() {
    const r = this.stage.getBoundingClientRect();
    this.z = this.fitZ;
    this.x = (r.width - this.img.naturalWidth * this.z) / 2;
    this.y = (r.height - this.img.naturalHeight * this.z) / 2;
    this.apply();
  }

  /** Between fitted and 100 %, at the stage's center or at a point. */
  private toggleZoom(px?: number, py?: number) {
    const r = this.stage.getBoundingClientRect();
    if (this.zoomed) return this.fit();
    // A photo smaller than the window is already at 100 %: double it.
    const target = this.fitZ >= 1 ? 2 : 1;
    this.zoomAt(target, px ?? r.width / 2, py ?? r.height / 2);
  }

  /** Zooms to z keeping the photo point under (px, py) in place. */
  private zoomAt(z: number, px: number, py: number) {
    if (!this.img.naturalWidth) return;
    z = Math.max(this.fitZ, Math.min(MAX_ZOOM, z));
    const u = (px - this.x) / this.z;
    const v = (py - this.y) / this.z;
    this.z = z;
    this.x = px - u * z;
    this.y = py - v * z;
    this.clampAndApply();
  }

  /** Keeps the photo covering the stage, or centered where it is smaller. */
  private clampAndApply() {
    const r = this.stage.getBoundingClientRect();
    const w = this.img.naturalWidth * this.z;
    const h = this.img.naturalHeight * this.z;
    this.x = w <= r.width ? (r.width - w) / 2 : Math.min(0, Math.max(r.width - w, this.x));
    this.y = h <= r.height ? (r.height - h) / 2 : Math.min(0, Math.max(r.height - h, this.y));
    this.apply();
  }

  private apply() {
    const s = this.img.style;
    s.width = `${this.img.naturalWidth * this.z}px`;
    s.height = `${this.img.naturalHeight * this.z}px`;
    s.transform = `translate(${this.x}px, ${this.y}px)`;
    const zoomed = this.zoomed;
    this.stage.classList.toggle("zoomed", zoomed);
    this.zoomChip.textContent = `${Math.round(this.z * 100)}%`;
    this.zoomChip.title = zoomed ? "恢复全图 (空格 / 0)" : "放大到 100% (空格 / 1)";
  }

  private wireGestures() {
    const st = this.stage;
    const local = (e: { clientX: number; clientY: number }) => {
      const r = st.getBoundingClientRect();
      return [e.clientX - r.left, e.clientY - r.top] as const;
    };
    const onPhoto = (t: EventTarget | null) => t === this.img || t === st;

    st.addEventListener("dblclick", (e) => {
      if (!onPhoto(e.target)) return;
      const [px, py] = local(e);
      this.toggleZoom(px, py);
    });

    // Trackpad: pinch arrives as ctrl+wheel (Chromium) or as gesture events
    // (WebKit); two-finger scrolling moves an enlarged photo.
    st.addEventListener(
      "wheel",
      (e) => {
        if (!this.img.naturalWidth) return;
        if (e.ctrlKey) {
          if (this.gestureStart) return;
          e.preventDefault();
          const [px, py] = local(e);
          this.zoomAt(this.z * Math.exp(-e.deltaY * 0.01), px, py);
        } else if (this.zoomed) {
          e.preventDefault();
          this.x -= e.deltaX;
          this.y -= e.deltaY;
          this.clampAndApply();
        }
      },
      { passive: false },
    );
    type GestureEvent = UIEvent & { scale: number; clientX: number; clientY: number };
    st.addEventListener("gesturestart", (e) => {
      e.preventDefault();
      this.gestureStart = this.z;
    });
    st.addEventListener("gesturechange", (ev) => {
      const e = ev as GestureEvent;
      e.preventDefault();
      if (!this.gestureStart) return;
      const [px, py] = local(e);
      this.zoomAt(this.gestureStart * e.scale, px, py);
    });
    st.addEventListener("gestureend", (e) => {
      e.preventDefault();
      this.gestureStart = 0;
    });

    // Dragging moves an enlarged photo.
    st.addEventListener("pointerdown", (e) => {
      if (e.button !== 0 || !this.zoomed || !onPhoto(e.target)) return;
      e.preventDefault();
      this.drag = { id: e.pointerId, x: e.clientX, y: e.clientY };
      try {
        st.setPointerCapture(e.pointerId); // keeps the drag going outside the window
      } catch {
        /* the pointer is already gone: the drag still works inside */
      }
      st.classList.add("dragging");
    });
    st.addEventListener("pointermove", (e) => {
      const d = this.drag;
      if (!d || d.id !== e.pointerId) return;
      this.x += e.clientX - d.x;
      this.y += e.clientY - d.y;
      d.x = e.clientX;
      d.y = e.clientY;
      this.clampAndApply();
    });
    const end = (e: PointerEvent) => {
      if (this.drag?.id !== e.pointerId) return;
      this.drag = null;
      st.classList.remove("dragging");
    };
    st.addEventListener("pointerup", end);
    st.addEventListener("pointercancel", end);
  }
}
