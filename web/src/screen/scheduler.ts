/**
 * When the worker paints. Damage comes one SPICE message at a time, and a busy screen sends them in bursts of a
 * few; the display takes one picture per refresh. The rules:
 *
 *  1. A paint waits until the burst is over: the paint is queued as a task of its own behind the messages that are
 *     already waiting to be read, so that a burst is painted once, not once for its first message and again for the rest.
 *  2. At most one paint between two frame callbacks, which are the fixed beat of the display: a burst that ends when
 *     a paint has been made since the last frame callback waits for the next one, and is painted there.
 *  3. Damage never waits longer than a refresh for a paint: a frame callback is asked for every frame while the screen
 *     changes (and for 250 ms after), and paints what is waiting. A screen that was still, or has had no paint in this
 *     refresh, paints at the end of the burst.
 *
 * The refresh is learned from the frame callbacks' own times, asked for one after the other (a quarter of the way up
 * the recent gaps, so that a skipped frame, which makes a double gap, does not count); it is for the record (the
 * Performance panel) and for tests: the paints follow the display's own callbacks, not a clock of ours, so they don't drift. The clock, the frame callback and the
 * deferral are given, so that the rules can be tested.
 */
export interface SchedulerHost {
  now(): number;
  /** Calls f once, at the next frame of the display, with that frame's time. */
  raf(f: (t: number) => void): void;
  /** Calls f as a task of its own, after the tasks that are already queued. */
  defer(f: () => void): void;
  paint(): void;
}

export class PaintScheduler {
  /** The refresh interval in ms, as learned. */
  interval = 1000 / 60;
  private dirty = false;
  private deferred = false;
  private ticking = false;
  /** A paint has been made since the last frame callback. */
  private painted = false;
  private lastDamage = -1e9;
  private lastFrame = 0;
  private gaps: number[] = [];

  constructor(private host: SchedulerHost) {}

  /** The picture changed. */
  damage() {
    this.dirty = true;
    this.lastDamage = this.host.now();
    if (!this.ticking) this.tick();
    if (this.deferred) return;
    this.deferred = true;
    this.host.defer(() => this.settle());
  }

  /** The burst is over (the messages that were waiting have been read). */
  private settle() {
    this.deferred = false;
    if (!this.dirty || this.painted) return;
    this.paint();
  }

  /** While the screen changes, a frame callback is asked for every frame (so the refresh can be learned from them in a row). */
  private tick() {
    this.ticking = true;
    this.painted = false;
    this.lastFrame = 0;
    this.host.raf((t) => this.frame(t));
  }

  private frame(t: number) {
    if (this.lastFrame > 0) this.learn(t - this.lastFrame);
    this.lastFrame = t;
    this.painted = false;
    if (this.dirty) this.paint();
    if (this.host.now() - this.lastDamage < QUIET_MS) this.host.raf((t2) => this.frame(t2));
    else this.ticking = false;
  }

  private paint() {
    this.dirty = false;
    this.painted = true;
    this.host.paint();
  }

  private learn(gap: number) {
    // Callbacks asked for in a row are a refresh apart, or several when the page was busy and skipped frames: a quarter of the way up
    // the recent gaps is the refresh, with the long ones ignored.
    if (gap < 3 || gap > 100) return;
    this.gaps.push(gap);
    if (this.gaps.length > 32) this.gaps.shift();
    if (this.gaps.length >= 4) {
      const s = [...this.gaps].sort((a, b) => a - b);
      this.interval = s[Math.floor(s.length / 4)]!;
    }
  }
}

/** How long after the last damage frame callbacks are still asked for. */
const QUIET_MS = 250;
