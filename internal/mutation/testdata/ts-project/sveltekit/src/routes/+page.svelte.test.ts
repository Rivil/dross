import { render } from "svelte/server";
import { expect, it } from "vitest";
import Page from "./+page.svelte";

it("summarises no items", () => {
  expect(render(Page).body).toContain("empty");
});

it("summarises one item", () => {
  expect(render(Page, { props: { items: ["a"] } }).body).toContain("one item");
});

it("counts several items", () => {
  expect(render(Page, { props: { items: ["a", "b"] } }).body).toContain("2 items");
});
