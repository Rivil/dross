// A [param] route: "[slug]" is a glob character class to an unescaped
// --mutate entry, so this file is dropped unless the path is escaped.

export function load({ params }: { params: { slug: string } }): { title: string } {
  const slug = params.slug.trim();
  if (slug === "") {
    return { title: "untitled" };
  }
  return { title: slug.replace(/-/g, " ") };
}
