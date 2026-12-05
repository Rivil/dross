<!-- A SvelteKit +page component: the route path itself is plain, the + is the point. -->
<script lang="ts">
  let { items = [] }: { items?: string[] } = $props();

  function summary(n: number): string {
    if (n === 0) {
      return "empty";
    }
    return n === 1 ? "one item" : n + " items";
  }
</script>

<h1>{summary(items.length)}</h1>
