/** The time, or null when there is none. The server sends the year 1 for a time that did not come. */
export function realTime(t?: string): Date | null {
  const at = t ? new Date(t) : null;
  return at && at.getFullYear() > 1000 ? at : null;
}
