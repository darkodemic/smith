import { bytes, isZeroTime, percent, relative, shortDigest, sizeText } from "@/lib/format";

describe("format", () => {
  it("formats sizes in binary units", () => {
    expect(bytes(0)).toBe("0 B");
    expect(bytes(900)).toBe("900 B");
    expect(bytes(1536)).toBe("1.5 KiB");
    expect(bytes(8 * 1024 ** 3)).toBe("8.0 GiB");
    expect(bytes(512 * 1024 ** 3)).toBe("512 GiB");
    expect(bytes(Number.NaN)).toBe("0 B");
  });

  it("formats shares", () => {
    expect(percent(0)).toBe("0%");
    expect(percent(37.5)).toBe("37.5%");
    expect(percent(112.25)).toBe("112%");
  });

  it("knows Go's zero time", () => {
    expect(isZeroTime("0001-01-01T00:00:00Z")).toBe(true);
    expect(isZeroTime("")).toBe(true);
    expect(isZeroTime(null)).toBe(true);
    expect(isZeroTime("2026-11-26T21:00:00Z")).toBe(false);
  });

  it("says how long ago a moment was, against the moment it is given", () => {
    const now = "2026-11-26T21:00:00Z";
    expect(relative("2026-11-26T20:59:40Z", now)).toBe("just now");
    expect(relative("2026-11-26T20:18:00Z", now)).toBe("42m ago");
    expect(relative("2026-11-25T19:00:00Z", now)).toBe("26h ago");
    expect(relative("2026-11-17T21:00:00Z", now)).toBe("9d ago");
    expect(relative("2026-11-27T02:00:00Z", now)).toBe("in 5h");
    expect(relative("0001-01-01T00:00:00Z", now)).toBe("never");
  });

  it("shortens a digest", () => {
    expect(shortDigest("sha256:863921f9e57b0a1c2d3e")).toBe("863921f9e57b");
    expect(shortDigest("863921f9e57b0a1c2d3e")).toBe("863921f9e57b");
  });
});

describe("sizeText", () => {
  it("writes a size exactly, in the largest unit that divides it or in bytes", () => {
    expect(sizeText(8 * 1024 ** 3)).toBe("8GiB");
    expect(sizeText(1536 * 1024 ** 2)).toBe("1536MiB");
    expect(sizeText(256 * 1024 ** 2)).toBe("256MiB");
    expect(sizeText(3 * 1024)).toBe("3KiB");
    expect(sizeText(2 * 1024 ** 4)).toBe("2TiB");
    // No unit divides it: the bytes, never a rounded number of a unit.
    expect(sizeText(1_000_000_000)).toBe("1000000000");
    expect(sizeText(0)).toBe("");
  });
});
