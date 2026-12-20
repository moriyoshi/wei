# What a machine uses

The **Usage** section of the machine's Overview shows how much of its processors, memory, network and disk a machine has used over the last
hour or the last 24 hours, and how full its disk is, and the environment's page shows the latest figures of every running machine beside it.
Nothing runs in the machine for this: the daemon asks Incus, one request for all machines, every 15 seconds. How it is
done and what it costs is in [configuration.md](configuration.md) (the `metrics` settings).

![The Usage section of a machine's Overview: five charts, Processors in use, Memory, Network, Disk and Disk space, over the last hour, with a Table fold-out under each.](images/web-ui/machine-usage.png)

*The Usage section of a machine's Overview.*

## The charts

| Chart | What it counts | Lines |
|---|---|---|
| **Processors in use** | Processors, as a number: 0.5 is half of one processor, 4.0 is four busy ones. | In use. The machine's limit as a dashed line, when it has one. |
| **Memory** | Bytes. *Used* is without the cache that the machine can give back, which is what decides whether it runs short. | Used, Cache, and the limit as a dashed line. |
| **Network** | Bytes per second, all of the machine's interfaces except the loopback added up. | Received, Sent. |
| **Disk** | Bytes per second read from and written to the machine's disks. | Read, Written. |
| **Disk space** | Bytes used on the machine's root file system (`/`, or the biggest one if there is none), as a level, not a rate. | Used, and the file system's size as a dashed line at the top of the chart. |

Each chart has one unit on one axis; two units are never put on one axis, which is why *Disk* (how much is read and
written) and *Disk space* (how much is used) are two charts. All of them share the time axis and the crosshair: point at
one and the others show their figures at the same time.

**Disk space** is drawn against the size of the file system: the top of the chart *is* the size, so the line shows how
full the disk is and a disk that is filling runs up to the dashed line. The chart says it in words too: "Now 13.4 GiB,
highest 14.1 GiB at 14:12. Size 32.0 GiB, 42% full.", and the crosshair says "13.4 GiB (42% of 32.0 GiB)". A restart
does not cut its line, since a restart does not empty a disk. A machine for which Incus gives no file system figures (a
virtual machine without the Incus agent) says so where the chart would be; a daemon that does not give them at all has
no such chart. The environment's small charts stay the four of processors, memory, network and disk traffic.

Above the charts the page can range over **1 hour** (a figure every 15 seconds) or **24 hours** (the mean of each minute
as the line, and the highest value of that minute as a light band over it, so that a spike that a mean would hide is
still seen).

## What a gap is

A figure that is not there is drawn as nothing, and a line is never drawn across it. It is not a zero:

- the machine was stopped, or Incus did not answer, or a sample was missed;
- the machine started again, so that its counters began anew (a **restart** is a mark, below);
- the daemon had not yet begun to keep figures: the page says "Figures begin at 14:03", and shades the time before it. The
  figures are kept in the daemon's memory (an hour in full, a day by the minute) and are lost when the daemon restarts.

When Incus gives no figure for a kind of machine at all (a virtual machine without the Incus agent has no processor
time, for instance), the chart says so in words where it would be, and the others draw as usual.

## Restarts and operations

A thin mark above the charts, on the same time axis, shows each time the machine restarted and each operation done to it
(up, halt, provision, snapshot and the others), with a faint line down through the charts. A mark has its name on hover
and on focus: "Provision, finished, 14:05:12, took 2m 0s". An operation that failed says so in its name, and has a cross.

## What the sampler is doing

The page says, in words, when the daemon is not sampling as usual: no machine runs (nothing is measured); the sampling is
paused because reading the figures would harm a machine, and why; Incus is slow, so the interval has grown; Incus can't
be reached. It is a note, not an error.

## The keyboard, and a table

- Each chart is one place in the order of the keyboard. **Left** and **Right** move the crosshair by one step (with Shift
  or Page Up and Page Down, ten), **Home** and **End** go to the ends and **Escape** lets go. The chart's header says what
  the figures were at the crosshair.
- The marks above the charts are one place; Left and Right go from mark to mark.
- Each chart has a **Table** fold-out (a triangle and the word, under the chart) that shows the figures as a table (newest first, "no figure" for a gap), for reading
  them off or with a screen reader. Every chart has a summary in words, "Now 0.52, highest 0.91 at 14:12.", which is also
  the chart's accessible name.
- Colour is not the only difference: the lines are named in a key and at their ends, and the tooltip and the table name
  them. In a high-contrast theme and in print the second line of a chart is dotted.

## When the page asks

The page asks for the first figures when the tab opens and then every 15 seconds (or the interval the daemon states), only
for the part that is new. It does not ask while the browser tab is hidden or another tab of the machine is shown, and asks
once when it is shown again. The environment's page makes one request for all of its machines, and none on a phone's narrow
screen, where the figures would not fit.

A daemon that does not keep figures (an older one) answers that it doesn't, and the page says so and does not ask again.
