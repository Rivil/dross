// A (group) route with a server load: "(marketing)" is a layout group, and the
// parentheses must reach Stryker as plain characters.

export function load({ url }: { url: URL }): { from: string } {
  const ref = url.searchParams.get("ref");
  if (ref === null || ref === "") {
    return { from: "direct" };
  }
  return { from: ref };
}
