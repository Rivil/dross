import { compile } from "svelte/compiler";
import { defineConfig } from "vitest/config";

// The SvelteKit-shaped sub-project. It has no package.json and no
// node_modules of its own: every import here, and stryker itself, resolves
// from the parent ts-project's pinned install.
export default defineConfig({
  // Vite's default cache is ./node_modules/.vite. Creating a node_modules here
  // would make npm treat this directory as the package root, and npx would
  // then fetch an unpinned stryker instead of the parent's.
  cacheDir: "../node_modules/.vite/sveltekit",
  plugins: [
    {
      // The parent's transform, copied: a route test that imports a .svelte
      // must compile it, and server output needs no DOM.
      name: "dross-fixture-svelte",
      enforce: "pre",
      transform(code, id) {
        if (!id.endsWith(".svelte")) {
          return null;
        }
        const { js } = compile(code, { filename: id, generate: "server" });
        return { code: js.code, map: js.map };
      },
    },
  ],
  test: {
    // Explicit, like the parent's: nothing outside this sub-project runs.
    include: ["src/**/*.test.ts"],
    environment: "node",
  },
});
