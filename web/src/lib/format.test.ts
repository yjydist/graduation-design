import { describe, expect, it } from "vitest";
import {
  EMPTY_PLACEHOLDER,
  formatInteger,
  formatIsoTimestamp,
  formatMinorAmount,
  formatOrEmpty,
  formatPercent,
  formatUnixSeconds,
  truncateMiddle,
} from "./format";

describe("Currency, number, timestamp, and empty formatting", () => {
  it("formats minor amounts cleanly with currency symbol and tabular precision", () => {
    expect(formatMinorAmount(80000)).toBe("¥800.00");
    expect(formatMinorAmount(100000)).toBe("¥1,000.00");
    expect(formatMinorAmount(120000)).toBe("¥1,200.00");
    expect(formatMinorAmount(1234567)).toBe("¥12,345.67");
    expect(formatMinorAmount(0)).toBe("¥0.00");
    expect(formatMinorAmount(5)).toBe("¥0.05");
    expect(formatMinorAmount(-12345)).toBe("-¥123.45");
    expect(formatMinorAmount(120000, "USD")).toBe("USD 1,200.00");
  });

  it("renders null, undefined, and non-finite amounts as em-dash placeholder", () => {
    expect(formatMinorAmount(null)).toBe(EMPTY_PLACEHOLDER);
    expect(formatMinorAmount(undefined)).toBe(EMPTY_PLACEHOLDER);
    expect(formatMinorAmount(Number.NaN)).toBe(EMPTY_PLACEHOLDER);
    expect(formatMinorAmount(Number.POSITIVE_INFINITY)).toBe(EMPTY_PLACEHOLDER);
  });

  it("formats integers, percentages, empty values, and UTC timestamps", () => {
    expect(formatInteger(12345)).toBe("12,345");
    expect(formatInteger(null)).toBe(EMPTY_PLACEHOLDER);

    expect(formatPercent(0.1234)).toBe("12.3%");
    expect(formatPercent(undefined)).toBe(EMPTY_PLACEHOLDER);

    expect(formatOrEmpty("")).toBe(EMPTY_PLACEHOLDER);
    expect(formatOrEmpty("   ")).toBe(EMPTY_PLACEHOLDER);
    expect(formatOrEmpty(null)).toBe(EMPTY_PLACEHOLDER);
    expect(formatOrEmpty(0)).toBe("0");
    expect(formatOrEmpty("A")).toBe("A");

    expect(formatUnixSeconds(1700000000, { utc: true })).toBe(
      "2023-11-14 22:13:20 UTC",
    );
    expect(
      formatUnixSeconds(1700000000, { utc: true, includeSeconds: false }),
    ).toBe("2023-11-14 22:13 UTC");
    expect(formatUnixSeconds(0)).toBe(EMPTY_PLACEHOLDER);
    expect(formatUnixSeconds(null)).toBe(EMPTY_PLACEHOLDER);

    expect(
      formatIsoTimestamp("2026-11-26T05:30:15Z", { utc: true }),
    ).toBe("2026-11-26 05:30:15 UTC");
    expect(formatIsoTimestamp(null)).toBe(EMPTY_PLACEHOLDER);

    expect(truncateMiddle("short")).toBe("short");
    expect(
      truncateMiddle("sha256:0123456789abcdef0123456789abcdef", 10, 6),
    ).toBe("sha256:012…abcdef");
  });
});
