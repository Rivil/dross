import { expect, it } from "vitest";
import { load } from "./+page.server";

it("reports a direct visit", () => {
  expect(load({ url: new URL("https://example.test/about") })).toEqual({ from: "direct" });
});

it("treats an empty ref as direct", () => {
  expect(load({ url: new URL("https://example.test/about?ref=") })).toEqual({ from: "direct" });
});

it("passes a referrer through", () => {
  expect(load({ url: new URL("https://example.test/about?ref=news") })).toEqual({ from: "news" });
});
