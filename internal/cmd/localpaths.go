package cmd

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// stripLocalPaths rewrites this machine's absolute paths in text that leaves
// it: the repo root to a repo-relative path, the home directory to ~. A solo
// reviewer quotes the absolute paths it read, and its findings land in the
// tracked changes.json and the PR body.
func stripLocalPaths(repoDir, s string) string {
	// With no home directory there is none to rewrite.
	home, _ := os.UserHomeDir()
	return rewriteLocalPaths(s, spellings(repoDir), spellings(home))
}

// rewriteLocalPaths replaces the repo roots before the home directories: the
// repo usually sits under home, and the more specific rewrite must win.
func rewriteLocalPaths(s string, repos, homes []string) string {
	for _, r := range repos {
		s = replaceRoot(s, r, "", ".")
	}
	for _, h := range homes {
		s = replaceRoot(s, h, "~/", "~")
	}
	return s
}

// spellings is every way dir may be written, longest first so that /private/x
// is replaced whole rather than leaving its prefix behind. macOS names its
// temp tree both with and without /private.
func spellings(dir string) []string {
	if !filepath.IsAbs(dir) {
		return nil
	}
	seen := map[string]bool{}
	add := func(p string) {
		// The filesystem root is in every path; replacing it would mangle them.
		if p = filepath.Clean(p); filepath.Dir(p) != p {
			seen[p] = true
		}
	}
	add(dir)
	// A directory that does not resolve has only the spelling it came with.
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		add(real)
	}
	for p := range seen {
		if rest, ok := strings.CutPrefix(p, "/private/"); ok {
			add("/" + rest)
		}
	}
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return out[i] < out[j]
	})
	return out
}

// replaceRoot replaces root where it stands as whole path segments: root/x
// becomes under+x, and root on its own becomes alone. A path that merely
// shares the prefix (root-old/x) or contains it (/mnt+root) is left as is.
func replaceRoot(s, root, under, alone string) string {
	var b strings.Builder
	for start := 0; ; {
		i := strings.Index(s[start:], root)
		if i < 0 {
			b.WriteString(s[start:])
			return b.String()
		}
		at := start + i
		end := at + len(root)
		b.WriteString(s[start:at])
		switch {
		case at > 0 && segmentByte(s[at-1]), continuesSegment(s[end:]):
			b.WriteString(root)
		case strings.HasPrefix(s[end:], "/"):
			b.WriteString(under)
			end++
		default:
			b.WriteString(alone)
		}
		start = end
	}
}

// continuesSegment reports whether rest carries on the path segment before it.
// A dot does only when a name follows: "repo.old" is another directory,
// "repo." ends a sentence.
func continuesSegment(rest string) bool {
	rest = strings.TrimLeft(rest, ".")
	return rest != "" && segmentByte(rest[0])
}

// segmentByte reports whether c is an ordinary byte of a file name. A dot
// counts: "x./root" is one path.
func segmentByte(c byte) bool {
	return c == '_' || c == '-' || c == '.' ||
		'0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}
