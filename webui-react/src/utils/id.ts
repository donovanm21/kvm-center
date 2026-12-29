/** A random ID of 32 hex digits. Not randomUUID(), which plain HTTP pages do not have. */
export function randomID(): string {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), (b) => b.toString(16).padStart(2, '0')).join('');
}
