import { describe, expect, it } from "vitest";
import { PRODUCT_CATALOG } from "@/domain/catalog";
import {
  MAX_CHAT_MESSAGE_CODEPOINTS,
  MAX_DRAFT_DESCRIPTION_CODEPOINTS,
  countCodePoints,
  validateChatMessage,
  validateDraft,
  validateDraftDescription,
  type DraftInput,
} from "./validation";

describe("Unicode code point counting and validation", () => {
  it("counts ASCII, CJK, and surrogate-pair emoji by Unicode code points", () => {
    expect(countCodePoints("")).toBe(0);
    expect(countCodePoints("hello")).toBe(5);
    expect(countCodePoints("采购一件P1")).toBe(6);
    // Single emoji uses 2 UTF-16 code units but 1 Unicode code point.
    expect("🚀".length).toBe(2);
    expect(countCodePoints("🚀")).toBe(1);
    expect(countCodePoints("采购🚀A1")).toBe(5);
  });

  it("enforces exact 4000-codepoint chat message boundary", () => {
    const exactEmoji = "🚀".repeat(MAX_CHAT_MESSAGE_CODEPOINTS);
    expect(exactEmoji.length).toBe(8000);
    const okResult = validateChatMessage(`  ${exactEmoji}  `);
    expect(okResult.ok).toBe(true);
    if (okResult.ok) {
      expect(okResult.count).toBe(MAX_CHAT_MESSAGE_CODEPOINTS);
    }

    const overLimit = `${exactEmoji}a`;
    const failResult = validateChatMessage(overLimit);
    expect(failResult.ok).toBe(false);
    if (!failResult.ok) {
      expect(failResult.count).toBe(MAX_CHAT_MESSAGE_CODEPOINTS + 1);
    }

    expect(validateChatMessage("   ").ok).toBe(false);
  });

  it("enforces exact 512-codepoint draft description boundary", () => {
    const exact = "购".repeat(MAX_DRAFT_DESCRIPTION_CODEPOINTS);
    expect(validateDraftDescription(exact).ok).toBe(true);

    const exactWithEmoji = "📦".repeat(MAX_DRAFT_DESCRIPTION_CODEPOINTS);
    expect(exactWithEmoji.length).toBe(1024);
    expect(validateDraftDescription(exactWithEmoji).ok).toBe(true);

    const over = `${exactWithEmoji}1`;
    expect(validateDraftDescription(over).ok).toBe(false);
    expect(validateDraftDescription("").ok).toBe(false);
  });
});

describe("draft validation", () => {
  const now = 1700000000;
  const draft: DraftInput = {
    productId: PRODUCT_CATALOG[0].productId,
    quantity: "2",
    maxAmountMinor: "100000",
    expiresAt: now + 2,
    delegateDid: "did:web:a.example%3A443:agent:a1",
    description: " 采购标准商品 ",
    mode: "RESOURCE_PREAUTH",
  };

  it("allows a server-selected delegate only on initial draft creation", () => {
    expect(validateDraft({ ...draft, delegateDid: "" }, now, true).ok).toBe(true);
    expect(validateDraft({ ...draft, delegateDid: "" }, now).ok).toBe(false);
    expect(validateDraft({ ...draft, delegateDid: "invalid" }, now, true).ok).toBe(false);
  });

  it("returns normalized values for a draft with a future deadline", () => {
    expect(validateDraft(draft, now)).toEqual({
      ok: true,
      fields: {
        ...draft,
        quantity: 2,
        maxAmountMinor: 100000,
        description: "采购标准商品",
      },
    });
  });

  it.each([null, now - 1, now, now + 1, now + 86401])("rejects deadline %s", (expiresAt) => {
    expect(validateDraft({ ...draft, expiresAt }, now)).toMatchObject({
      ok: false,
      errors: { expiresAt: expect.any(String) },
    });
  });

  it("accepts a deadline exactly 24 hours ahead", () => {
    expect(validateDraft({ ...draft, expiresAt: now + 86400 }, now).ok).toBe(true);
  });

  it.each([
    "did:web:a.example:agent:bad value",
    "did:web:a.example:agent:bad\tvalue",
    "did:web:a.example:agent:",
    "did:web:a.example:agent:..",
    " did:web:a.example:agent:a1",
  ])("rejects DID %s", (delegateDid) => {
    expect(validateDraft({ ...draft, delegateDid }, now)).toMatchObject({
      ok: false,
      errors: { delegateDid: expect.any(String) },
    });
  });

  it("reports all invalid draft fields on the same submission", () => {
    const invalid = {
      ...draft,
      productId: "unknown",
      quantity: "1.5",
      maxAmountMinor: "9007199254740992",
      description: " ",
    };
    expect(validateDraft(invalid, now)).toMatchObject({
      ok: false,
      errors: {
        productId: expect.any(String),
        quantity: expect.any(String),
        maxAmountMinor: expect.any(String),
        description: expect.any(String),
      },
    });
  });
});
