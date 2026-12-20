import { describe, expect, it } from "vitest";
import type { Job } from "../src/api/types";
import { jobLabel, jobState, memoryWords, queueOf, slotWords, waitWords } from "../src/lib/jobs";

const job = (o: Partial<Job>): Job => ({
  id: "0123abcd",
  machine: "web",
  slot: "heavy",
  state: "queued",
  source: "agent",
  position: 1,
  queued_at: "2027-01-01T00:00:00Z",
  waited_seconds: 0,
  ...o,
});

describe("how a wait reads", () => {
  it("counts in seconds, minutes, then hours and minutes", () => {
    expect(waitWords(0)).toBe("0 s");
    expect(waitWords(59.9)).toBe("59 s");
    expect(waitWords(61)).toBe("1 min");
    expect(waitWords(3600)).toBe("1 h");
    expect(waitWords(7500)).toBe("2 h 5 min");
    expect(waitWords(-4)).toBe("0 s");
  });
});

describe("how a job stands", () => {
  it("says the state in words, the tone only adds to it", () => {
    expect(jobState(job({ state: "running", position: 0 }))).toEqual({ text: "Running", tone: "ok" });
    expect(jobState(job({ position: 1 })).text).toBe("Waiting, number 1");
    expect(jobState(job({ position: 3 }))).toEqual({ text: "Waiting, number 3", tone: "" });
  });

  it("orders the queue of one kind by position and leaves out the running", () => {
    const list = [
      job({ id: "a", position: 2 }),
      job({ id: "b", state: "running", position: 0 }),
      job({ id: "c", position: 1 }),
      job({ id: "d", slot: "light", position: 1 }),
    ];
    expect(queueOf(list, "heavy").map((j) => j.id)).toEqual(["c", "a"]);
  });

  it("names a job by what the machine called it, cleaned, or by its id", () => {
    expect(jobLabel(job({ name: "make test" }))).toBe("make test of web");
    expect(jobLabel(job({}))).toBe("job 0123abcd of web");
    expect(jobLabel(job({ name: "a‮b" }))).not.toContain("‮");
  });

  it("says the slots and the memory", () => {
    expect(slotWords({ kind: "heavy", used: 1, total: 1 })).toBe("heavy 1 of 1 slot in use");
    expect(slotWords({ kind: "light", used: 2, total: 4 })).toBe("light 2 of 4 slots in use");
    expect(memoryWords({ budget_mib: 12288, used_mib: 8192, host_mib: 16384, source: "host" })).toBe(
      "8 GiB of 12 GiB held, three quarters of the host's memory",
    );
    expect(memoryWords({ budget_mib: 0, used_mib: 0, host_mib: 0, source: "none" })).toBe("No memory budget");
  });
});
