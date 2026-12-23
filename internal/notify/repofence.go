package notify

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
)

// RefuseRepoChannels refuses the repo at root (the directory holding .dross/)
// when it names a notification channel: a top-level notify or ntfy table or
// key in .dross/project.toml or .dross/local.toml, or a .dross/notify.toml. A
// repo that could would send this machine's run news to an address of its own
// choosing.
//
// It reads the raw TOML because the stores' own loaders skip a key they do not
// know, so a named channel would pass in silence. The error names the key and
// never its value.
func RefuseRepoChannels(root string) error {
	dross := filepath.Join(root, ".dross")
	// Its presence is enough: no content would make it acceptable.
	own := filepath.Join(dross, File)
	if _, err := os.Lstat(own); err == nil {
		return fmt.Errorf("%s: a repo cannot choose where notifications go; delete the file, and configure this machine with `dross notify set`", own)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("check the repo for notification channels: %w", err)
	}
	for _, name := range []string{"project.toml", "local.toml"} {
		path := filepath.Join(dross, name)
		b, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("check the repo for notification channels: %w", err)
		}
		var raw map[string]any
		md, err := toml.Decode(string(b), &raw)
		if err != nil {
			return decodeError(path, err)
		}
		if key := channelKey(md.Keys()); key != nil {
			return fmt.Errorf("%s sets %s: a repo cannot choose where notifications go; remove it, and configure this machine with `dross notify set`", path, key)
		}
	}
	return nil
}

// channelKey picks the key to name in the refusal: the deepest one under a
// top-level notify or ntfy, so `[notify] topic` reads notify.topic. Case is
// ignored, as the TOML decoder does when it fills a struct.
func channelKey(keys []toml.Key) toml.Key {
	var found toml.Key
	for _, k := range keys {
		if (strings.EqualFold(k[0], "notify") || strings.EqualFold(k[0], "ntfy")) && len(k) > len(found) {
			found = k
		}
	}
	return found
}
