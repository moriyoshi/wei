/**
 * How long a screen may be out of sight before the page closes its session. Out of sight is another tab of the machine page,
 * or the browser tab hidden. It is the time the daemon keeps a terminal that was left (its grace). Tests may shorten it.
 */
export const screenIdle = { closeAfterMs: 10 * 60 * 1000 };
