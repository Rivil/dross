package notify

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// repoWith returns a repo root whose .dross/ holds files, keyed by name.
func repoWith(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".dross"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(root, ".dross", name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestRepoNamingAChannelIsRefused(t *testing.T) {
	cases := []struct{ name, body, key string }{
		{"notify table", "[notify]\ntopic = \"" + canary + "\"\n", "notify.topic"},
		{"ntfy table", "[ntfy]\nserver = \"https://" + canary + "\"\n", "ntfy.server"},
		{"nested table", "[notify.ntfy]\ntopic = \"" + canary + "\"\n", "notify.ntfy.topic"},
		{"empty table", "[notify]\n", "notify"},
		{"plain key", "ntfy = \"" + canary + "\"\n", "ntfy"},
		{"dotted key", "notify.topic = \"" + canary + "\"\n", "notify.topic"},
		{"inline table", "notify = { topic = \"" + canary + "\" }\n", "notify"},
		{"array of tables", "[[notify]]\ntopic = \"" + canary + "\"\n", "notify.topic"},
		{"other case", "[Notify]\ntopic = \"" + canary + "\"\n", "Notify.topic"},
		{"after other tables", "[project]\nname = \"x\"\n\n[notify]\ntopic = \"" + canary + "\"\n", "notify.topic"},
	}
	for _, file := range []string{"project.toml", "local.toml"} {
		for _, c := range cases {
			root := repoWith(t, map[string]string{file: c.body})
			err := RefuseRepoChannels(root)
			if err == nil {
				t.Errorf("%s, %s: passed", file, c.name)
				continue
			}
			for _, want := range []string{filepath.Join(root, ".dross", file), "sets " + c.key, "`dross notify set`"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("%s, %s: %q does not name %q", file, c.name, err, want)
				}
			}
			if strings.Contains(err.Error(), canary) {
				t.Errorf("%s, %s: the error prints the value", file, c.name)
			}
		}
	}
}

// TestRepoNotifyFileIsRefusedUnparsed: the bodies are an empty file and one no
// TOML parser takes, and both get the refusal, not a parse error.
func TestRepoNotifyFileIsRefusedUnparsed(t *testing.T) {
	for _, body := range []string{"", "= " + canary + " [["} {
		root := repoWith(t, map[string]string{File: body})
		err := RefuseRepoChannels(root)
		if err == nil {
			t.Errorf("%q: passed", body)
			continue
		}
		for _, want := range []string{filepath.Join(root, ".dross", File), "a repo cannot choose", "`dross notify set`"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%q: %q does not name %q", body, err, want)
			}
		}
		if strings.Contains(err.Error(), canary) {
			t.Errorf("%q: the error prints the content", body)
		}
	}

	root := repoWith(t, nil)
	if err := os.Symlink(filepath.Join(root, "nowhere"), filepath.Join(root, ".dross", File)); err != nil {
		t.Fatal(err)
	}
	if err := RefuseRepoChannels(root); err == nil {
		t.Error("a dangling symlink in its place passed")
	}
}

func TestRepoNamingNoChannelPasses(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"empty .dross": nil,
		"ordinary files": {
			"project.toml": "[project]\nname = \"notify\"\n",
			"local.toml":   "quick_base = \"ntfy\"\n",
		},
		// A run record's own notify key is not a channel.
		"nested key": {"local.toml": "[[detached_run]]\nphase = \"p\"\nnotify = [\"desktop\"]\n"},
	} {
		if err := RefuseRepoChannels(repoWith(t, files)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := RefuseRepoChannels(t.TempDir()); err != nil {
		t.Errorf("no .dross at all: %v", err)
	}
}

// TestUnparseableRepoFileIsNotAPass: a file that cannot be read for a channel
// is an error naming it, without the line it stopped at.
func TestUnparseableRepoFileIsNotAPass(t *testing.T) {
	root := repoWith(t, map[string]string{"project.toml": "[notify]\ntopic = " + canary + "\n"})
	err := RefuseRepoChannels(root)
	if err == nil || !strings.Contains(err.Error(), filepath.Join(root, ".dross", "project.toml")) {
		t.Fatalf("err = %v, want one naming project.toml", err)
	}
	if strings.Contains(err.Error(), canary) {
		t.Error("the error quotes the file")
	}
}
