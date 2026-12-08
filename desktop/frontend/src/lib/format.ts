// Formatting of the values the screens show. Nothing here reads the clock:
// a relative time is relative to a moment the caller passes, which is the
// time of the snapshot on the screen, so a row never claims to be fresher
// than the data it came with.

const units: [number, string][] = [
  [1024 ** 4, "TiB"],
  [1024 ** 3, "GiB"],
  [1024 ** 2, "MiB"],
  [1024, "KiB"],
];

/** bytes formats a size in binary units: 1.5 GiB, 512 MiB, 0 B. */
export function bytes(n: number): string {
  if (!Number.isFinite(n) || n <= 0) return "0 B";
  for (const [size, unit] of units) {
    if (n >= size) {
      const value = n / size;
      return `${value >= 100 ? value.toFixed(0) : value.toFixed(1)} ${unit}`;
    }
  }
  return `${n.toFixed(0)} B`;
}

/** percent formats a share with at most one decimal: 12.5%, 100%. */
export function percent(n: number): string {
  if (!Number.isFinite(n)) return "–";
  return `${n >= 100 || Number.isInteger(n) ? n.toFixed(0) : n.toFixed(1)}%`;
}

/** isZeroTime reports the zero value of Go's time.Time and anything unparsable. */
export function isZeroTime(value: string | null | undefined): boolean {
  if (!value) return true;
  const t = Date.parse(value);
  return Number.isNaN(t) || t <= Date.parse("0001-01-02T00:00:00Z");
}

/** relative says how long before `now` a moment was: "just now", "5m ago", "3d ago". */
export function relative(value: string | null | undefined, now: string | number | Date): string {
  if (isZeroTime(value)) return "never";
  const then = Date.parse(value as string);
  const ref = now instanceof Date ? now.getTime() : typeof now === "number" ? now : Date.parse(now);
  if (Number.isNaN(ref)) return "";
  const seconds = Math.round((ref - then) / 1000);
  if (seconds < 0) return until(-seconds);
  if (seconds < 45) return "just now";
  const minutes = Math.round(seconds / 60);
  if (minutes < 60) return `${minutes}m ago`;
  const hours = Math.round(minutes / 60);
  if (hours < 48) return `${hours}h ago`;
  return `${Math.round(hours / 24)}d ago`;
}

function until(seconds: number): string {
  if (seconds < 60) return "in under a minute";
  const minutes = Math.round(seconds / 60);
  if (minutes < 60) return `in ${minutes}m`;
  const hours = Math.round(minutes / 60);
  if (hours < 48) return `in ${hours}h`;
  return `in ${Math.round(hours / 24)}d`;
}

/** absolute formats a moment for a tooltip or a detail row, in local time. */
export function absolute(value: string | null | undefined): string {
  if (isZeroTime(value)) return "never";
  return new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "short" }).format(new Date(value as string));
}

/** shortDigest shortens an image id or digest to twelve characters after the algorithm. */
export function shortDigest(value: string): string {
  const hex = value.includes(":") ? value.slice(value.indexOf(":") + 1) : value;
  return hex.slice(0, 12);
}

/**
 * sizeText writes a number of bytes as the configuration writes a size,
 * exactly: the largest binary unit that divides it ("8GiB", "1536MiB"), or
 * the plain number of bytes when none does, which the configuration reads
 * as well. What it returns parses back to the same number.
 */
export function sizeText(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return "";
  const units: [string, number][] = [
    ["TiB", 1024 ** 4],
    ["GiB", 1024 ** 3],
    ["MiB", 1024 ** 2],
    ["KiB", 1024],
  ];
  for (const [unit, size] of units) if (bytes % size === 0) return `${bytes / size}${unit}`;
  return String(bytes);
}
