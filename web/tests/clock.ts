// Clock times are shown in the browser's language ("17:05" or "5:05 PM"), so a test matches either and not one of them.
/** A time as regular-expression source: hours and minutes. */
export const HM = String.raw`\d{1,2}:\d\d(?:\s?[AP]M)?`;
/** A time as regular-expression source: hours, minutes and seconds. */
export const HMS = String.raw`\d{1,2}:\d\d:\d\d(?:\s?[AP]M)?`;
