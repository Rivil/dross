# toolchain-pinning

Dross now installs the exact Go, Node and .NET versions a repo pins on its granted remote host, uses them for every run there, and can remove them again.

## What changes

- `dross remote bootstrap --apply` installs the pinned runtimes and tools into one dross-owned directory beside the workdir. The host's PATH, shell profiles, Go bin and global npm packages are untouched.
- Versions come from `go.mod`, `.nvmrc` or `package.json` engines, and `global.json`. A runtime the repo needs but doesn't pin is refused, naming the file to add. No built-in recipe installs `latest`.
- Downloads are checked against the publisher's checksum. A mismatch is refused and leaves no partial install.
- The bootstrap dry run and `dross doctor` report a wrong version as a mismatch, not as installed.
- A changed pin installs the new version and removes the old one. Unchanged pins install nothing.
- New `dross remote clean`: a dry run by default. `--apply` removes the toolchain; `--all --apply` also removes the synced repo copy and run directories.
- Bootstrap and clean refuse to change the toolchain while a dross run is in flight on the host.

## Evidence

- Verify: **pass**, 11/11 criteria covered
- Mutation score: 94.8% (2053 killed, 112 survived, none left unclassified)
- Full suite: green, 74 packages
- Live check on a real Fedora host, repeated 2026-12-30: pass in 48s; 5 installed, all removed, host unchanged

## Known limits

- A refusal can't name the run if the lock holder takes more than about 2s to record itself. Nothing on the host is changed either way.
- If a host's own runtime changes after bootstrap, runs keep using it until the next bootstrap.
- Anything a lane's own install line puts outside dross's directory must be removed by hand. Clean lists those lines.
- Non-blocking reviewer notes are in `.dross/phases/toolchain-pinning/changes.json`.

🤖 Generated with [Claude Code](https://claude.com/claude-code)
