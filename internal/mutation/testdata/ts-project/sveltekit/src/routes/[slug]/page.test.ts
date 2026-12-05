import { expect, it } from "vitest";
import { load } from "./+page";

it("turns a slug into a title", () => {
  expect(load({ params: { slug: "beef-stew" } })).toEqual({ title: "beef stew" });
});

it("names a blank slug", () => {
  expect(load({ params: { slug: "  " } })).toEqual({ title: "untitled" });
});
